package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/protocol"
	relayclient "github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/client"
	"github.com/libp2p/go-libp2p/p2p/protocol/circuitv2/relay"
	ma "github.com/multiformats/go-multiaddr"
)

const (
	gameTunnelProtocol = protocol.ID("/wonemu/t2-datagram/1.0.0")
	gameMaxDatagram    = 2048
	gameMaxSessions    = 32
	gameHandshake      = 3 * time.Second
	gameIdle           = 75 * time.Second
	gameWrite          = 5 * time.Second
)

var gameLoopback = net.IPv4(127, 0, 0, 1)

type gameRelayACL map[peer.ID]bool

func (a gameRelayACL) AllowReserve(id peer.ID, _ ma.Multiaddr) bool { return a[id] }
func (a gameRelayACL) AllowConnect(src peer.ID, _ ma.Multiaddr, dst peer.ID) bool {
	return a[src] && a[dst]
}

func gameRelayResources() relay.Resources {
	resources := relay.DefaultResources()
	// Default circuits (2 min, 128 KiB) are for rendezvous, not matches.
	// Keep this dedicated relay bounded and restricted to named peers.
	resources.Limit = &relay.RelayLimit{Duration: 30 * time.Minute, Data: 64 << 20}
	resources.MaxReservations = gameMaxSessions
	resources.MaxCircuits = gameMaxSessions
	return resources
}

func newGameRelay(h host.Host, acl gameRelayACL) (*relay.Relay, error) {
	return relay.New(h, relay.WithResources(gameRelayResources()), relay.WithACL(acl))
}

type gameTunnel struct {
	ctx           context.Context
	host          host.Host
	port          uint16
	relay         *peer.AddrInfo
	mu            sync.Mutex
	incoming      map[peer.ID]bool
	outgoing      map[peer.ID]*gameSession
	reservedUntil atomic.Int64
	opening       atomic.Bool
}

type gameSession struct {
	udp      *net.UDPConn
	stream   network.Stream
	address  string
	route    string
	finished chan struct{}
}

func newGameTunnel(ctx context.Context, h host.Host, port uint16, relayPeer *peer.AddrInfo) *gameTunnel {
	g := &gameTunnel{ctx: ctx, host: h, port: port, relay: relayPeer,
		incoming: make(map[peer.ID]bool), outgoing: make(map[peer.ID]*gameSession)}
	if port != 0 {
		h.SetStreamHandler(gameTunnelProtocol, g.serve)
		if relayPeer != nil {
			go g.renewReservation()
		}
	}
	return g
}

func (g *gameTunnel) reserve(ctx context.Context) (time.Time, error) {
	dial := network.WithForceDirectDial(ctx, "wonemu game relay reservation")
	if err := g.host.Connect(dial, *g.relay); err != nil {
		return time.Time{}, err
	}
	r, err := relayclient.Reserve(dial, g.host, *g.relay)
	if err != nil {
		return time.Time{}, err
	}
	g.reservedUntil.Store(r.Expiration.Unix())
	return r.Expiration, nil
}

func (g *gameTunnel) reservationExpiry() int64 {
	expiry := g.reservedUntil.Load()
	if g.relay == nil || expiry <= time.Now().Unix() ||
		g.host.Network().Connectedness(g.relay.ID) != network.Connected {
		return 0
	}
	return expiry
}

func (g *gameTunnel) renewReservation() {
	n := g.host.Network()
	lost := make(chan struct{}, 1)
	watcher := &network.NotifyBundle{
		DisconnectedF: func(n network.Network, c network.Conn) {
			if c.RemotePeer() != g.relay.ID || n.Connectedness(g.relay.ID) == network.Connected {
				return
			}
			// The old reservation is tied to the lost direct connection.
			// Never block libp2p's notification path or reconnect from it.
			g.reservedUntil.Store(0)
			select {
			case lost <- struct{}{}:
			default:
			}
		},
	}
	n.Notify(watcher)
	defer n.StopNotify(watcher)
	for g.ctx.Err() == nil {
		// A failed dial waits for the bounded retry timer. Don't carry over
		// a notification from that attempt into a later successful lease.
		select {
		case <-lost:
		default:
		}
		ctx, cancel := context.WithTimeout(g.ctx, 10*time.Second)
		expires, err := g.reserve(ctx)
		cancel()
		wait := 5 * time.Second
		var wake <-chan struct{}
		if err == nil {
			wake = lost
			wait = time.Until(expires) / 2
			if wait > time.Minute {
				wait = time.Minute // periodic refresh also covers relay-side expiry
			}
			if wait < time.Second {
				wait = time.Second
			}
		} else {
			g.reservedUntil.Store(0)
		}
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-wake:
			g.reservedUntil.Store(0)
		case <-g.ctx.Done():
		}
		timer.Stop()
	}
}

func (g *gameTunnel) serve(s network.Stream) {
	defer s.Reset()
	id := s.Conn().RemotePeer()
	g.mu.Lock()
	if g.incoming[id] || len(g.incoming) >= gameMaxSessions {
		g.mu.Unlock()
		return
	}
	g.incoming[id] = true
	g.mu.Unlock()
	defer func() { g.mu.Lock(); delete(g.incoming, id); g.mu.Unlock() }()

	_ = s.SetDeadline(time.Now().Add(gameHandshake))
	var request [2]byte
	if _, err := io.ReadFull(s, request[:]); err != nil {
		return
	}
	// No hostname, address, or arbitrary target supplied over the network.
	if g.port == 0 || binary.BigEndian.Uint16(request[:]) != g.port {
		_ = writeGameBytes(s, []byte{0})
		_ = s.Close()
		return
	}
	udp, err := net.DialUDP("udp4", &net.UDPAddr{IP: gameLoopback},
		&net.UDPAddr{IP: gameLoopback, Port: int(g.port)})
	if err != nil {
		return
	}
	defer udp.Close()
	if err := writeGameBytes(s, []byte{1}); err != nil {
		return
	}
	_ = s.SetDeadline(time.Time{})
	bridgeGame(g.ctx, s, udp, true)
}

func (g *gameTunnel) dial(ctx context.Context, id peer.ID) (network.Stream, error) {
	direct, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	s, directErr := g.host.NewStream(network.WithForceDirectDial(direct, "wonemu game direct"), id, gameTunnelProtocol)
	cancel()
	if directErr == nil {
		return s, nil
	}
	if g.relay == nil {
		return nil, fmt.Errorf("direct mesh game unavailable and no game relay configured: %w", directErr)
	}
	g.host.Peerstore().AddAddrs(g.relay.ID, g.relay.Addrs, peerstore.TempAddrTTL)
	circuit, err := ma.NewMultiaddr("/p2p/" + g.relay.ID.String() + "/p2p-circuit")
	if err != nil {
		return nil, err
	}
	addrs := make([]ma.Multiaddr, 0, len(g.relay.Addrs))
	for _, addr := range g.relay.Addrs {
		addrs = append(addrs, addr.Encapsulate(circuit))
	}
	g.host.Peerstore().AddAddrs(id, addrs, peerstore.TempAddrTTL)
	return g.host.NewStream(network.WithAllowLimitedConn(ctx, "wonemu game relay"), id, gameTunnelProtocol)
}

func (g *gameTunnel) open(id peer.ID, port uint16) (*gameSession, error) {
	if id == g.host.ID() || port == 0 {
		return nil, errors.New("invalid mesh game destination")
	}
	session := &gameSession{finished: make(chan struct{})}
	g.mu.Lock()
	if g.outgoing[id] != nil || len(g.outgoing) >= gameMaxSessions {
		g.mu.Unlock()
		return nil, errors.New("a tunnel to this peer is already open or local capacity is full")
	}
	g.outgoing[id] = session
	g.mu.Unlock()
	var ok bool
	defer func() {
		if !ok {
			g.mu.Lock()
			delete(g.outgoing, id)
			g.mu.Unlock()
		}
	}()
	ctx, cancel := context.WithTimeout(g.ctx, 6*time.Second)
	defer cancel()
	s, err := g.dial(ctx, id)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !ok {
			_ = s.Reset()
		}
	}()
	_ = s.SetDeadline(time.Now().Add(gameHandshake))
	var request [2]byte
	binary.BigEndian.PutUint16(request[:], port)
	if err := writeGameBytes(s, request[:]); err != nil {
		return nil, err
	}
	var response [1]byte
	if _, err := io.ReadFull(s, response[:]); err != nil {
		return nil, fmt.Errorf("read game tunnel admission: %w", err)
	}
	if response[0] != 1 {
		return nil, errors.New("mesh host does not serve the requested game port")
	}
	udp, err := net.ListenUDP("udp4", &net.UDPAddr{IP: gameLoopback})
	if err != nil {
		return nil, err
	}
	_ = s.SetDeadline(time.Time{})
	g.mu.Lock()
	session.udp, session.stream = udp, s
	session.address = udp.LocalAddr().String()
	session.route = "direct"
	if _, err := s.Conn().RemoteMultiaddr().ValueForProtocol(ma.P_CIRCUIT); err == nil {
		session.route = "relay"
	}
	g.mu.Unlock()
	ok = true
	go func() {
		bridgeGame(g.ctx, s, udp, false)
		g.mu.Lock()
		delete(g.outgoing, id)
		g.mu.Unlock()
		close(session.finished)
	}()
	return session, nil
}

func (g *gameTunnel) close(id peer.ID) error {
	g.mu.Lock()
	session := g.outgoing[id]
	if session == nil || session.udp == nil {
		g.mu.Unlock()
		return errors.New("no open game tunnel for this peer")
	}
	_ = session.udp.Close()
	g.mu.Unlock()
	select {
	case <-session.finished:
		return nil
	case <-g.ctx.Done():
		return g.ctx.Err()
	case <-time.After(time.Second):
		return errors.New("game tunnel is still closing")
	}
}

func writeGameBytes(w io.Writer, data []byte) error {
	for len(data) != 0 {
		n, err := w.Write(data)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func readGameDatagram(r io.Reader, buf []byte) (int, error) {
	var header [2]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return 0, err
	}
	n := int(binary.BigEndian.Uint16(header[:]))
	if n < 1 || n > gameMaxDatagram || n > len(buf) {
		return 0, errors.New("invalid game datagram length")
	}
	return io.ReadFull(r, buf[:n])
}

// One authenticated stream and one loopback socket per player. Length framing
// preserves datagram boundaries. Only the first loopback game source is used
// on the client; replies cannot be redirected by other local sockets.
func bridgeGame(ctx context.Context, stream network.Stream, udp *net.UDPConn, server bool) {
	var game atomic.Pointer[net.UDPAddr]
	var last atomic.Int64
	start := time.Now()
	touch := func() { last.Store(time.Since(start).Nanoseconds()) }
	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		var frame [2 + gameMaxDatagram + 1]byte
		for {
			// An extra byte lets us detect an oversized/truncated UDP packet
			// and discard the whole packet rather than sending a prefix.
			n, addr, err := udp.ReadFromUDP(frame[2:])
			if err != nil {
				return
			}
			if n < 1 || n > gameMaxDatagram {
				continue
			}
			if !server {
				game.CompareAndSwap(nil, addr)
				if !addr.IP.Equal(game.Load().IP) || addr.Port != game.Load().Port {
					continue
				}
			}
			touch()
			binary.BigEndian.PutUint16(frame[:2], uint16(n))
			_ = stream.SetWriteDeadline(time.Now().Add(gameWrite))
			if err := writeGameBytes(stream, frame[:n+2]); err != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		var packet [gameMaxDatagram]byte
		for {
			n, err := readGameDatagram(stream, packet[:])
			if err != nil {
				return
			}
			if server {
				_, err = udp.Write(packet[:n])
			} else if addr := game.Load(); addr != nil {
				_, err = udp.WriteToUDP(packet[:n], addr)
			}
			if err != nil {
				return
			}
			touch()
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
selectLoop:
	for {
		select {
		case <-done:
			_ = udp.Close()
			_ = stream.Reset()
			<-done
			return
		case <-ctx.Done():
			break selectLoop
		case <-tick.C:
			if time.Since(start)-time.Duration(last.Load()) >= gameIdle {
				break selectLoop
			}
		}
	}
	_ = udp.Close()
	_ = stream.Reset()
	<-done
	<-done
}

func parseGamePort(value string) (uint16, error) {
	if value == "" {
		return 0, nil
	}
	p, err := strconv.ParseUint(value, 10, 16)
	if err != nil {
		return 0, errors.New("game port must be a numeric UDP port (0 disables hosting)")
	}
	return uint16(p), nil
}

func (d *daemon) handleGameTunnelCommand(cmd command) {
	result := output{Type: cmd.Op + "_result", RequestID: cmd.RequestID}
	id, err := peer.Decode(cmd.Owner)
	if err != nil || id.String() != cmd.Owner {
		result.Error = "invalid game peer ID"
		d.emit(result)
		return
	}
	if cmd.Op == "mesh_game_tunnel_close" {
		if err := d.game.close(id); err != nil {
			result.Error = err.Error()
		}
		d.emit(result)
		return
	}
	// The control socket is local; allow only one negotiation in flight,
	// without delaying game proofs that use this same reader.
	if !d.game.opening.CompareAndSwap(false, true) {
		result.Error = "a game tunnel is already negotiating"
		d.emit(result)
		return
	}
	go func() {
		session, err := d.game.open(id, cmd.GamePort)
		if err != nil {
			result.Error = err.Error()
		} else {
			result.PeerID, result.Address, result.GameRoute = id.String(), session.address, session.route
		}
		d.game.opening.Store(false)
		d.emit(result)
	}()
}
