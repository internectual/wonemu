package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"flag"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestSignedServerRecord(t *testing.T) {
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	ad := serverAdvertisement{Version: 1, Owner: id.String(), Address: "192.0.2.1:28000", MissionType: "Katabatic",
		MaxPlayers: 16, IssuedAt: now.Unix(), ExpiresAt: now.Unix() + 30, Sequence: now.UnixNano()}
	ad.ServerID = advertisementID(ad.Owner, ad.Address)
	sig, err := signServerRecord(key, ad)
	if err != nil || !verifyServerRecord(ad, sig) {
		t.Fatal("a valid owner signature did not verify", err)
	}
	d := &daemon{servers: make(map[string]serverAdvertisement), serverSignatures: make(map[string][]byte), serverSeen: make(map[string]serverWatermark)}
	for label, change := range map[string]func(*serverAdvertisement){
		"owner":    func(a *serverAdvertisement) { a.Owner = "another owner" },
		"address":  func(a *serverAdvertisement) { a.Address = "192.0.2.2:28000" },
		"mission":  func(a *serverAdvertisement) { a.MissionType = "Slapdash" },
		"expiry":   func(a *serverAdvertisement) { a.ExpiresAt++ },
		"sequence": func(a *serverAdvertisement) { a.Sequence++ },
	} {
		changed := ad
		change(&changed)
		d.receiveServer(changed, sig, "")
		if len(d.servers) != 0 {
			t.Fatalf("cached record with tampered %s", label)
		}
	}
	d.receiveServer(ad, nil, "")
	d.receiveServer(ad, sig, "wrong gossip author")
	if len(d.servers) != 0 {
		t.Fatal("unsigned snapshot or mismatched gossip author was accepted")
	}
	d.receiveServer(ad, sig, "")
	newer := ad
	newer.Sequence++
	newer.MissionType = "Slapdash"
	newer.ExpiresAt = newer.IssuedAt + 10
	newSig, err := signServerRecord(key, newer)
	if err != nil {
		t.Fatal(err)
	}
	d.receiveServer(newer, newSig, "")
	d.receiveServer(ad, sig, "")
	rows := d.liveServers()
	if len(rows) != 1 || rows[0] != newer {
		t.Fatalf("older record replaced newer one: %+v", rows)
	}
	if validAdvertisement(newer, now.Add(11*time.Second)) {
		t.Fatal("expired advertisement validated")
	}
	d.expireServers(now.Add(11 * time.Second))
	d.receiveServer(ad, sig, "")
	if len(d.servers) != 0 {
		t.Fatal("old, longer lease resurrected the expired newer record")
	}
}

func TestDiscoverySidecarProcess(t *testing.T) {
	if os.Getenv("WON_TEST_DISCOVERY_PROCESS") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg == "--" {
			os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
			flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
			main()
			os.Exit(0)
		}
	}
	t.Fatal("missing sidecar arguments")
}

type discoveryProcess struct {
	ready  output
	events chan output
	input  io.WriteCloser
	cmd    *exec.Cmd
}

func (p *discoveryProcess) stop() {
	if p.cmd != nil {
		_ = p.input.Close()
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
		p.cmd = nil
	}
}

func (p *discoveryProcess) rows(t *testing.T) []serverAdvertisement {
	t.Helper()
	p.send(t, command{Op: "list_servers", RequestID: "check"})
	return p.wait(t, "server_list").Servers
}

func (p *discoveryProcess) send(t *testing.T, cmd command) {
	t.Helper()
	if err := json.NewEncoder(p.input).Encode(cmd); err != nil {
		t.Fatal(err)
	}
}

func (p *discoveryProcess) wait(t *testing.T, kind string) output {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case msg, ok := <-p.events:
			if !ok || msg.Type == "error" {
				t.Fatalf("sidecar failed waiting for %s: %+v", kind, msg)
			}
			if msg.Type == kind {
				return msg
			}
		case <-timer.C:
			t.Fatalf("sidecar timeout waiting for %s", kind)
		}
	}
}

func startDiscoveryProcess(t *testing.T, ctx context.Context, state, listen string, bootstrap ...string) *discoveryProcess {
	t.Helper()
	args := []string{"-test.run=^TestDiscoverySidecarProcess$", "--", "--state-dir", state, "--listen", listen}
	for _, address := range bootstrap {
		args = append(args, "--bootstrap", address)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Env = append(os.Environ(), "WON_TEST_DISCOVERY_PROCESS=1")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &discoveryProcess{cmd: cmd, input: input, events: make(chan output, 64)}
	t.Cleanup(p.stop)
	go func() {
		defer close(p.events)
		dec := json.NewDecoder(stdout)
		for {
			var msg output
			if err := dec.Decode(&msg); err != nil {
				return
			}
			select {
			case p.events <- msg:
			case <-ctx.Done():
				return
			}
		}
	}()
	p.ready = p.wait(t, "ready")
	return p
}

func requireDiscoveryRow(t *testing.T, p *discoveryProcess, timeout time.Duration, match func(serverAdvertisement) bool) serverAdvertisement {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rows := p.rows(t)
		for _, ad := range rows {
			if match(ad) {
				return ad
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("expected matching row on peer %s, got %+v", p.ready.PeerID, rows)
		}
		time.Sleep(150 * time.Millisecond)
	}
}

func TestBootstrapSnapshotAndRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	loopback := "/ip4/127.0.0.1/tcp/0"
	root := t.TempDir()
	dead := startDiscoveryProcess(t, ctx, filepath.Join(root, "dead"), loopback)
	dead.stop()
	seedState := filepath.Join(root, "alternate")
	seed := startDiscoveryProcess(t, ctx, seedState, loopback)
	seedAddr := seed.ready.Addrs[0]
	seedListen := strings.Split(seedAddr, "/p2p/")[0]
	seeds := []string{dead.ready.Addrs[0], seedAddr}
	ownerState := filepath.Join(root, "owner")
	owner := startDiscoveryProcess(t, ctx, ownerState, loopback, seeds...)
	ad := serverRequest{Address: "192.0.2.10:28000", MissionType: "Katabatic", MaxPlayers: 16, TTLSeconds: 60, LeaseOnly: true}
	owner.send(t, command{Op: "announce_server", Server: ad})
	ownerID := owner.ready.PeerID
	isOwner := func(a serverAdvertisement) bool { return a.Owner == ownerID }
	initial := requireDiscoveryRow(t, seed, 14*time.Second, isOwner)

	// No origin online and the first configured seed is down. An unrelated
	// neighbor can pass along the signed lease without extending its expiry.
	owner.stop()
	clientState := filepath.Join(root, "client")
	client := startDiscoveryProcess(t, ctx, clientState, loopback, seeds...)
	if got := requireDiscoveryRow(t, client, 14*time.Second, isOwner); got != initial {
		t.Fatalf("cached snapshot changed the owner's lease: old=%+v got=%+v", initial, got)
	}
	client.stop()
	client = startDiscoveryProcess(t, ctx, clientState, loopback, seeds...)
	if got := requireDiscoveryRow(t, client, 14*time.Second, isOwner); got != initial {
		t.Fatalf("restarted client did not recover the original lease: %+v", got)
	}

	// Restart the remaining seed on the same key/address after the client and
	// owner have both started retrying. The new short lease requires refreshes
	// more often than the old 30s heartbeat.
	seed.stop()
	owner = startDiscoveryProcess(t, ctx, ownerState, loopback, seeds...)
	ad.LeaseOnly, ad.TTLSeconds, ad.MissionType = false, 10, "Slapdash"
	owner.send(t, command{Op: "announce_server", Server: ad})
	seed = startDiscoveryProcess(t, ctx, seedState, seedListen)
	if seed.ready.Addrs[0] != seedAddr {
		t.Fatalf("seed address failed to survive restart: %s", seed.ready.Addrs[0])
	}
	isUpdate := func(a serverAdvertisement) bool { return isOwner(a) && a.MissionType == "Slapdash" }
	updated := requireDiscoveryRow(t, client, 16*time.Second, isUpdate)
	requireDiscoveryRow(t, client, 10*time.Second, func(a serverAdvertisement) bool {
		return isUpdate(a) && a.Sequence > updated.Sequence && a.ExpiresAt > updated.ExpiresAt
	})

	ad.LeaseOnly, ad.MissionType = true, "Final lease"
	owner.send(t, command{Op: "announce_server", Server: ad})
	final := requireDiscoveryRow(t, client, 10*time.Second, func(a serverAdvertisement) bool {
		return isOwner(a) && a.MissionType == "Final lease"
	})
	// Keep the owner process online: an explicit lease has to expire anyway.
	for time.Now().Unix() <= final.ExpiresAt {
		time.Sleep(200 * time.Millisecond)
	}
	if rows := client.rows(t); len(rows) != 0 {
		t.Fatalf("a cached lease was extended or resurrected: %+v", rows)
	}
}

func TestBootstrapAddressGrouping(t *testing.T) {
	key, _, _ := crypto.GenerateEd25519Key(rand.Reader)
	id, _ := peer.IDFromPrivateKey(key)
	one := "/ip4/127.0.0.1/tcp/4000/p2p/" + id.String()
	two := "/ip4/127.0.0.1/tcp/4001/p2p/" + id.String()
	infos, err := parseBootstrapPeers([]string{one, two})
	if err != nil || len(infos) != 1 || len(infos[0].Addrs) != 2 {
		t.Fatalf("expected two places to dial the same peer: %+v %v", infos, err)
	}
	if _, err := parseBootstrapPeers([]string{"/p2p/" + id.String()}); err == nil {
		t.Fatal("address with only peer ID was accepted")
	}
	if _, err := parseBootstrapPeers([]string{"/ip4/" + net.IPv4(127, 0, 0, 1).String() + "/tcp/4001"}); err == nil {
		t.Fatal("address without peer ID was accepted")
	}
}
