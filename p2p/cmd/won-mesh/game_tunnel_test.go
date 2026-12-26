package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"

	libp2p "github.com/libp2p/go-libp2p"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/peer"
	relayclient "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
)

func gameTestHost(t *testing.T, listen string, options ...libp2p.Option) host.Host {
	t.Helper()
	p := libp2p.NoListenAddrs
	if listen != "" {
		p = libp2p.ListenAddrStrings(listen)
	}
	h, err := libp2p.New(append([]libp2p.Option{p, libp2p.EnableRelay()}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func TestGameTunnelDirectAndRelay(t *testing.T) {
	for _, route := range []string{"direct", "relay"} {
		t.Run(route, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			target, err := net.ListenUDP("udp4", &net.UDPAddr{IP: gameLoopback})
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			go func() {
				payload := make([]byte, gameMaxDatagram)
				for {
					n, addr, err := target.ReadFromUDP(payload)
					if err != nil {
						return
					}
					_, _ = target.WriteToUDP(payload[:n], addr)
				}
			}()
			var gateway *peer.AddrInfo
			loopback := "/ip4/127.0.0.1/tcp/0"
			hostListen := loopback
			if route == "relay" {
				hostListen = "" // without any server listener a direct dial cannot succeed
			}
			server, client := gameTestHost(t, hostListen), gameTestHost(t, "")
			if route == "relay" {
				r := gameTestHost(t, loopback)
				service, err := newGameRelay(r, gameRelayACL{server.ID(): true, client.ID(): true})
				if err != nil {
					t.Fatal(err)
				}
				defer service.Close()
				gateway = &peer.AddrInfo{ID: r.ID(), Addrs: r.Addrs()}
				outsider := gameTestHost(t, "")
				if _, err := relayclient.Reserve(ctx, outsider, *gateway); err == nil {
					t.Fatal("private relay granted an unlisted peer a reservation")
				}
			}
			port := uint16(target.LocalAddr().(*net.UDPAddr).Port)
			serverGame := newGameTunnel(ctx, server, port, nil)
			if gateway != nil {
				serverGame.relay = gateway
				if _, err := serverGame.reserve(ctx); err != nil {
					t.Fatal(err)
				}
				outsider := newGameTunnel(ctx, gameTestHost(t, ""), 0, gateway)
				if _, err := outsider.open(server.ID(), port); err == nil {
					t.Fatal("private relay accepted an unlisted source")
				}
			} else if err := client.Connect(ctx, peer.AddrInfo{ID: server.ID(), Addrs: server.Addrs()}); err != nil {
				t.Fatal(err)
			}
			clientGame := newGameTunnel(ctx, client, 0, gateway)
			if _, err := clientGame.open(server.ID(), port^1); err == nil {
				t.Fatal("the sidecar accepted a port outside its configured Tribes 2 socket")
			}
			session, err := clientGame.open(server.ID(), port)
			if err != nil {
				t.Fatal(err)
			}
			if session.route != route {
				t.Fatalf("game path = %s, want %s", session.route, route)
			}
			if _, err := clientGame.open(server.ID(), port); err == nil {
				t.Fatal("duplicate session to the same peer")
			}
			addr, err := net.ResolveUDPAddr("udp4", session.address)
			if err != nil || !addr.IP.Equal(gameLoopback) {
				t.Fatalf("not loopback: %v %v", addr, err)
			}
			game, err := net.DialUDP("udp4", nil, addr)
			if err != nil {
				t.Fatal(err)
			}
			defer game.Close()
			if err := game.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}

			foreign, err := net.DialUDP("udp4", nil, addr)
			if err != nil {
				t.Fatal(err)
			}
			defer foreign.Close()
			buf := make([]byte, gameMaxDatagram)
			start := time.Now()
			for i := 0; i < 145; i++ {
				want := bytes.Repeat([]byte{byte(i)}, 1300)
				if i == 1 {
					// Oversized input is not forwarded/truncated. A different local
					// sender cannot divert the selected game socket's replies.
					_, _ = game.Write(make([]byte, gameMaxDatagram+1))
					_, _ = foreign.Write([]byte("not this game's socket"))
				}
				if i == 144 {
					want = bytes.Repeat([]byte{byte(i)}, gameMaxDatagram)
				}
				if _, err := game.Write(want); err != nil {
					t.Fatal(err)
				}
				n, err := game.Read(buf)
				if err != nil || !bytes.Equal(buf[:n], want) {
					t.Fatalf("datagram %d, length %d: %v", i, n, err)
				}
			}
			t.Logf("145 round trips (~185 KiB per direction), mean %v", time.Since(start)/145)
			if err := clientGame.close(server.ID()); err != nil {
				t.Fatal(err)
			}
			select {
			case <-session.finished:
			default:
				t.Fatal("session did not close")
			}
		})
	}
}

func TestGameFrameValidation(t *testing.T) {
	for _, size := range []uint16{0, gameMaxDatagram + 1, 65535} {
		var frame [2]byte
		binary.BigEndian.PutUint16(frame[:], size)
		if _, err := readGameDatagram(bytes.NewReader(frame[:]), make([]byte, gameMaxDatagram)); err == nil {
			t.Errorf("invalid frame length accepted: %d", size)
		}
	}
	if _, err := readGameDatagram(bytes.NewReader([]byte{0, 3, 1}), make([]byte, 3)); err != io.ErrUnexpectedEOF {
		t.Fatalf("truncated frame, got %v", err)
	}
}

func TestGameRelayRestartRestoresReservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	target, err := net.ListenUDP("udp4", &net.UDPAddr{IP: gameLoopback})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	go func() {
		var buf [gameMaxDatagram]byte
		for {
			n, addr, err := target.ReadFromUDP(buf[:])
			if err != nil {
				return
			}
			_, _ = target.WriteToUDP(buf[:n], addr)
		}
	}()
	gamePort := uint16(target.LocalAddr().(*net.UDPAddr).Port)
	relayHost := gameTestHost(t, "/ip4/127.0.0.1/tcp/0")
	relayAddr := peer.AddrInfo{ID: relayHost.ID(), Addrs: relayHost.Addrs()}
	relayKey := relayHost.Peerstore().PrivKey(relayHost.ID())
	server, client := gameTestHost(t, ""), gameTestHost(t, "")
	acl := gameRelayACL{server.ID(): true, client.ID(): true}
	service, err := newGameRelay(relayHost, acl)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	hostGame := newGameTunnel(ctx, server, gamePort, &relayAddr)
	clientGame := newGameTunnel(ctx, client, 0, &relayAddr)
	until := time.Now().Add(5 * time.Second)
	for hostGame.reservationExpiry() == 0 && time.Now().Before(until) {
		time.Sleep(20 * time.Millisecond)
	}
	before, err := clientGame.open(server.ID(), gamePort)
	if err != nil || before.route != "relay" {
		t.Fatalf("initial relay tunnel: %v %v", before, err)
	}
	if err := relayHost.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-before.finished:
	case <-time.After(4 * time.Second):
		t.Fatal("broken circuit did not close the UDP session")
	}

	if hostGame.reservationExpiry() != 0 {
		t.Fatal("disconnected relay still reported a live reservation")
	}

	// Keep the relay offline long enough that a reconnect may have to retry
	// rather than succeed on the initial disconnect notification.
	time.Sleep(time.Second)
	restarted := gameTestHost(t, relayAddr.Addrs[0].String(), libp2p.Identity(relayKey))
	service2, err := newGameRelay(restarted, acl)
	if err != nil {
		t.Fatal(err)
	}
	defer service2.Close()
	start := time.Now()
	var after *gameSession
	for time.Since(start) < 12*time.Second {
		after, err = clientGame.open(server.ID(), gamePort)
		if err == nil {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("relay did not regain a usable reservation in time: %v", err)
	}
	if after == before || after.route != "relay" {
		t.Fatalf("expected a new relayed session, got %v", after)
	}
	addr, err := net.ResolveUDPAddr("udp4", after.address)
	if err != nil {
		t.Fatal(err)
	}
	game, err := net.DialUDP("udp4", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	_ = game.SetDeadline(time.Now().Add(3 * time.Second))
	want := []byte("game data after relay restart")
	if _, err := game.Write(want); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, gameMaxDatagram)
	if n, err := game.Read(got); err != nil || !bytes.Equal(got[:n], want) {
		t.Fatalf("no game reply after reconnect: length=%d err=%v", n, err)
	}
	t.Logf("new game tunnel after relay restart in %v", time.Since(start))
}
