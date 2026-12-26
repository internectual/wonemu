package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	libp2p "github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/peer"
	pbv2 "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/pb"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	ma "github.com/multiformats/go-multiaddr"
)

func TestGameRelayRenewsWithoutInterruptingGame(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Second)
	defer cancel()
	target, err := net.ListenUDP("udp4", &net.UDPAddr{IP: gameLoopback})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		var buf [gameMaxDatagram]byte
		for {
			n, source, err := target.ReadFromUDP(buf[:])
			if err != nil {
				return
			}
			_, _ = target.WriteToUDP(buf[:n], source)
		}
	}()
	port := uint16(target.LocalAddr().(*net.UDPAddr).Port)
	host, first, late := gameTestHost(t, ""), gameTestHost(t, ""), gameTestHost(t, "")
	node := gameTestHost(t, "/ip4/127.0.0.1/tcp/0")
	resources := gameRelayResources()
	resources.ReservationTTL = 8 * time.Second
	service, err := relay.New(node, relay.WithResources(resources),
		relay.WithACL(gameRelayACL{host.ID(): true, first.ID(): true, late.ID(): true}))
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	gateway := &peer.AddrInfo{ID: node.ID(), Addrs: node.Addrs()}
	server := newGameTunnel(ctx, host, port, gateway)
	var firstExpiry int64
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
		if firstExpiry = server.reservationExpiry(); firstExpiry != 0 {
			break
		}
	}
	if firstExpiry == 0 {
		t.Fatal("missing initial reservation")
	}
	original := time.Unix(firstExpiry, 0)
	tracks := host.Network().ConnsToPeer(node.ID())
	if len(tracks) != 1 {
		t.Fatalf("want one original host-to-relay connection, got %d", len(tracks))
	}
	link := tracks[0]
	connect := func(c *gameTunnel) (*gameSession, *net.UDPConn) {
		t.Helper()
		s, err := c.open(host.ID(), port)
		if err != nil {
			t.Fatal(err)
		}
		if s.route != "relay" {
			t.Fatalf("expected relay, got %s", s.route)
		}
		addr, err := net.ResolveUDPAddr("udp4", s.address)
		if err != nil {
			t.Fatal(err)
		}
		game, err := net.DialUDP("udp4", nil, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = game.Close() })
		return s, game
	}
	ping := func(sock *net.UDPConn, message string) {
		t.Helper()
		_ = sock.SetDeadline(time.Now().Add(time.Second))
		if _, err := sock.Write([]byte(message)); err != nil {
			t.Fatal(err)
		}
		var buf [gameMaxDatagram]byte
		n, err := sock.Read(buf[:])
		if err != nil || !bytes.Equal(buf[:n], []byte(message)) {
			t.Fatalf("missing gameplay reply for %q: %q (%v)", message, buf[:n], err)
		}
	}
	firstGame := newGameTunnel(ctx, first, 0, gateway)
	ongoing, sock := connect(firstGame)
	var renewed int64
	for i := 0; time.Now().Before(original); i++ {
		ping(sock, fmt.Sprintf("established player %d", i))
		if expiry := server.reservationExpiry(); expiry > firstExpiry &&
			time.Now().Before(original) {
			renewed = expiry
		}
		select {
		case <-ongoing.finished:
			t.Fatal("existing player's tunnel closed during reservation renewal")
		default:
		}
		time.Sleep(100 * time.Millisecond)
	}
	if renewed <= firstExpiry {
		t.Fatal("host did not observe a later expiration before the original reservation expired")
	}
	// Expired relay entries may linger until the relay's cleanup tick. The
	// observed advance above is necessary; late connection alone is not proof.
	if len(late.Network().Conns()) != 0 || link.IsClosed() {
		t.Fatal("the late peer was preconnected or the original relay link changed")
	}
	ping(sock, "established player after original expiry")
	lateGame := newGameTunnel(ctx, late, 0, gateway)
	_, lateSock := connect(lateGame)
	ping(lateSock, "late player after original expiry")
	ping(sock, "established player alongside late player")
	if link.IsClosed() {
		t.Fatal("renewal was achieved by reconnecting the host to the relay")
	}
	t.Logf("observed expiry advance by %ds on the original relay connection", renewed-firstExpiry)
}

// The external retail fixture starts this helper from a Go test binary.
// It is not linked into the sidecar shipped to actual players.
func TestRunShortGameRelay(t *testing.T) {
	raw := os.Getenv("WONEMU_TEST_SHORT_RELAY")
	if raw == "" {
		t.Skip("for the isolated retail renewal fixture")
	}
	var cfg struct {
		State   string   `json:"state"`
		Members []string `json:"members"`
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	mapping, err := os.ReadFile("/proc/self/uid_map")
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(mapping))
	wan, err := net.InterfaceByName("t2wan")
	if os.Getuid() != 0 || len(fields) != 3 || fields[2] != "1" || err != nil {
		t.Fatal("only run inside the root-mapped private NAT fixture")
	}
	addrs, err := wan.Addrs()
	if err != nil || !strings.Contains(fmt.Sprint(addrs), "192.0.2.1/24") {
		t.Fatal("the fixture WAN is missing its private test address")
	}
	key, err := loadMeshIdentity(cfg.State)
	if err != nil {
		t.Fatal(err)
	}
	acl := make(gameRelayACL)
	for _, pk := range cfg.Members {
		id, err := peer.Decode(pk)
		if err != nil {
			t.Fatal(err)
		}
		acl[id] = true
	}
	if len(acl) != 3 {
		t.Fatal("expected one host and exactly two named client peers")
	}
	node := gameTestHost(t, "/ip4/192.0.2.1/tcp/27400", libp2p.Identity(key))
	resources := gameRelayResources()
	resources.ReservationTTL = 18 * time.Second
	reserver, err := peer.Decode(cfg.Members[0])
	if err != nil {
		t.Fatal(err)
	}
	metrics := &fixtureRelayMetrics{MetricsTracer: relay.NewMetricsTracer(),
		gameRelayACL: acl, reserver: reserver, ttl: resources.ReservationTTL}
	service, err := relay.New(node, relay.WithResources(resources), relay.WithACL(metrics),
		relay.WithMetricsTracer(metrics))
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	fixtureRelayEvent(map[string]any{"type": "ready", "peer_id": node.ID().String()})
	// The fixture closes stdin when done. The test timeout also bounds its lifetime.
	_, _ = io.Copy(io.Discard, os.Stdin)
}

type fixtureRelayMetrics struct {
	relay.MetricsTracer
	gameRelayACL
	reserver peer.ID
	ttl      time.Duration
	started  atomic.Int64
}

func (m *fixtureRelayMetrics) AllowReserve(id peer.ID, addr ma.Multiaddr) bool {
	if id != m.reserver || !m.gameRelayACL.AllowReserve(id, addr) {
		return false
	}
	// The single game host requests reservations serially. The relay stamps
	// the expiry between this ACL call and the successful response write.
	m.started.Store(time.Now().UnixMilli())
	return true
}

func (m *fixtureRelayMetrics) ReservationRequestHandled(status pbv2.Status) {
	if status == pbv2.Status_OK {
		now := time.Now()
		fixtureRelayEvent(map[string]any{"type": "lease_ack",
			"acked_unix_ms": now.UnixMilli(),
			// The wire expiration is truncated to whole seconds.
			"expiry_lower_unix_ms": m.started.Load() + m.ttl.Milliseconds() - 1000,
			"expiry_upper_unix_ms": now.Add(m.ttl).UnixMilli()})
	}
}

func fixtureRelayEvent(event map[string]any) {
	data, err := json.Marshal(event)
	if err == nil {
		fmt.Fprintln(os.Stdout, string(data))
	}
}
