// won-mesh is an experimental libp2p sidecar. It exchanges signed server and
// file announcements with peers and uses newline-delimited JSON on stdin/stdout
// as the wonemu IPC boundary. It does not yet handle player identity,
// community records, or private chat.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	libp2p "github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	pubsub "github.com/libp2p/go-libp2p-pubsub"
	"github.com/libp2p/go-libp2p/core/crypto"
	cryptopb "github.com/libp2p/go-libp2p/core/crypto/pb"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/discovery/routing"
	ma "github.com/multiformats/go-multiaddr"
)

const (
	topicName           = "wonemu/mesh-events/1"
	discoveryNS         = "wonemu/community/1"
	dhtProtocol         = protocol.ID("/wonemu")
	maxMessageSize      = 16 * 1024
	maxTTLSeconds       = 10 * 60
	maxAdvertisements   = 10_000
	maxPerOwner         = 64
	maxSharedFiles      = 2_000
	maxFilesPerOwner    = 32
	maxChatPeers        = 10_000
	maxPresenceRecords  = 50_000
	maxPresencePerOwner = 32
	chatPresenceTTL     = 90
	maxAuthMessageSize  = 32 * 1024
	maxAuthPerPeer      = 8
	maxPendingAuth      = 4096
	maxAuthStreams      = 256
	maxFileSize         = 2 << 30
	fileProtocol        = protocol.ID("/wonemu/file/1.0.0")
	limitedFileProtocol = protocol.ID("/wonemu/file-limited/1.0.0")
	authProtocol        = protocol.ID("/wonemu/auth/1.0.0")
)

type serverAdvertisement struct {
	Version     int    `json:"version"`
	Owner       string `json:"owner"`
	ServerID    string `json:"server_id"`
	Address     string `json:"address"`
	GameType    string `json:"game_type,omitempty"`
	MissionType string `json:"mission_type,omitempty"`
	PlayerCount uint32 `json:"player_count"`
	MaxPlayers  uint32 `json:"max_players"`
	Sequence    int64  `json:"sequence"`
	IssuedAt    int64  `json:"issued_at"`
	ExpiresAt   int64  `json:"expires_at"`
}

type wireMessage struct {
	Type            string              `json:"type"`
	Server          serverAdvertisement `json:"server,omitempty"`
	ServerSignature []byte              `json:"server_signature,omitempty"`
	File            fileManifest        `json:"file,omitempty"`
	Chat            chatMessage         `json:"chat,omitempty"`
	Presence        chatPresence        `json:"presence,omitempty"`
	SHA256          string              `json:"sha256,omitempty"`
	Sequence        int64               `json:"sequence,omitempty"`
}

type chatMessage struct {
	Version  int    `json:"version"`
	Owner    string `json:"owner"`
	Command  string `json:"command"`
	Channel  string `json:"channel"`
	Text     string `json:"text"`
	Sequence int64  `json:"sequence"`
	IssuedAt int64  `json:"issued_at"`
}

type chatPresence struct {
	Version   int    `json:"version"`
	Owner     string `json:"owner"`
	Channel   string `json:"channel"`
	Online    bool   `json:"online"`
	Sequence  int64  `json:"sequence"`
	IssuedAt  int64  `json:"issued_at"`
	ExpiresAt int64  `json:"expires_at"`
}

type command struct {
	DownloadLimitKiB int           `json:"download_limit_kib,omitempty"`
	GamePort         uint16        `json:"game_port,omitempty"`
	RequestID        string        `json:"request_id,omitempty"`
	Op               string        `json:"op"`
	Server           serverRequest `json:"server,omitempty"`
	Path             string        `json:"path,omitempty"`
	Owner            string        `json:"owner,omitempty"`
	Hash             string        `json:"hash,omitempty"`
	Destination      string        `json:"destination,omitempty"`
	Command          string        `json:"command,omitempty"`
	Channel          string        `json:"channel,omitempty"`
	Text             string        `json:"text,omitempty"`
	ChallengeID      string        `json:"challenge_id,omitempty"`
	ServerPeerID     string        `json:"server_peer_id,omitempty"`
	ClientNonce      string        `json:"client_nonce,omitempty"`
	ServerNonce      string        `json:"server_nonce,omitempty"`
	Ciphertext       string        `json:"ciphertext,omitempty"`
	Certificate      string        `json:"certificate,omitempty"`
	Response         string        `json:"response,omitempty"`
	Username         string        `json:"username,omitempty"`
	GUID             string        `json:"guid,omitempty"`
	Fingerprint      string        `json:"fingerprint,omitempty"`
	Authenticated    bool          `json:"authenticated,omitempty"`
	Proof            string        `json:"proof,omitempty"`
	Transcript       string        `json:"transcript,omitempty"`
	PublicKey        string        `json:"public_key,omitempty"`
	Signature        string        `json:"signature,omitempty"`
	Error            string        `json:"error,omitempty"`
}

type fileManifest struct {
	Version   int    `json:"version"`
	Owner     string `json:"owner"`
	Name      string `json:"name"`
	Extension string `json:"extension"`
	SHA256    string `json:"sha256"`
	Size      int64  `json:"size"`
	Sequence  int64  `json:"sequence"`
	IssuedAt  int64  `json:"issued_at"`
	ExpiresAt int64  `json:"expires_at"`
}

type sharedFile struct {
	manifest fileManifest
	path     string
}

type chatRate struct {
	started time.Time
	count   int
}

type serverRequest struct {
	Address     string `json:"address"`
	GameType    string `json:"game_type,omitempty"`
	MissionType string `json:"mission_type,omitempty"`
	PlayerCount uint32 `json:"player_count"`
	MaxPlayers  uint32 `json:"max_players"`
	TTLSeconds  int64  `json:"ttl_seconds,omitempty"`
	LeaseOnly   bool   `json:"lease_only,omitempty"`
}

type output struct {
	Profile           *publicProfile        `json:"profile,omitempty"`
	FileDownloadLimit bool                  `json:"file_download_limit,omitempty"`
	Address           string                `json:"address,omitempty"`
	GameRoute         string                `json:"game_route,omitempty"`
	ReservedUntil     int64                 `json:"reserved_until,omitempty"`
	Type              string                `json:"type"`
	RequestID         string                `json:"request_id,omitempty"`
	PeerID            string                `json:"peer_id,omitempty"`
	Addrs             []string              `json:"addrs,omitempty"`
	Server            *serverAdvertisement  `json:"server,omitempty"`
	Servers           []serverAdvertisement `json:"servers,omitempty"`
	File              *fileManifest         `json:"file,omitempty"`
	Files             []fileManifest        `json:"files,omitempty"`
	Path              string                `json:"path,omitempty"`
	Owner             string                `json:"owner,omitempty"`
	Hash              string                `json:"hash,omitempty"`
	Command           string                `json:"command,omitempty"`
	Channel           string                `json:"channel,omitempty"`
	Text              string                `json:"text,omitempty"`
	Online            bool                  `json:"online,omitempty"`
	Certificate       string                `json:"certificate,omitempty"`
	ClientNonce       string                `json:"client_nonce,omitempty"`
	ChallengeID       string                `json:"challenge_id,omitempty"`
	Response          string                `json:"response,omitempty"`
	Error             string                `json:"error,omitempty"`
	ServerPeerID      string                `json:"server_peer_id,omitempty"`
	ServerNonce       string                `json:"server_nonce,omitempty"`
	Ciphertext        string                `json:"ciphertext,omitempty"`
	Username          string                `json:"username,omitempty"`
	GUID              string                `json:"guid,omitempty"`
	Fingerprint       string                `json:"fingerprint,omitempty"`
	Authenticated     bool                  `json:"authenticated,omitempty"`
	PublicKey         string                `json:"public_key,omitempty"`
	Signature         string                `json:"signature,omitempty"`
	Nonce             string                `json:"nonce,omitempty"`
	Verified          bool                  `json:"verified,omitempty"`
}

type daemon struct {
	profileEnabled             bool
	profileState               string
	profileServe, profileFetch chan struct{}
	game                       *gameTunnel
	ctx                        context.Context
	host                       host.Host
	topic                      *pubsub.Topic
	sub                        *pubsub.Subscription
	owner                      string
	mu                         sync.Mutex
	servers                    map[string]serverAdvertisement
	sequence                   map[string]int64
	local                      map[string]localServerLease
	serverPublishMu            sync.Mutex
	serverSignatures           map[string][]byte
	serverSeen                 map[string]serverWatermark
	serverSyncSlots            chan struct{}
	serverSyncServed           map[peer.ID]time.Time
	files                      map[string]fileManifest
	filePublishMu              sync.Mutex
	shared                     map[string]sharedFile
	revoked                    map[string]time.Time
	chatSequences              map[string]int64
	chatRates                  map[string]chatRate
	chatPresence               map[string]chatPresence
	presenceSeq                map[string]int64
	localChannels              map[string]bool
	authMu                     sync.Mutex
	authPending                map[string]chan command
	clientAuth                 map[string]network.Stream
	authRates                  map[string]chatRate
	authSlots                  chan struct{}
	authSequence               uint64
	transferSlots              chan struct{}
	outMu                      sync.Mutex
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "identity" {
		if err := runIdentityCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fatal(err.Error())
		}
		return
	}
	stateDir := flag.String("state-dir", "", "directory for the persistent mesh key (required)")
	requireIdentity := flag.Bool("require-identity", os.Getenv("WON_MESH_REQUIRE_IDENTITY") == "1", "require a pre-created or restored mesh identity")
	listen := flag.String("listen", "/ip4/0.0.0.0/tcp/0", "libp2p listen multiaddress")
	var bootstrap multiaddrFlags
	flag.Var(&bootstrap, "bootstrap", "bootstrap peer multiaddress (repeatable)")
	gamePortText := flag.String("game-port", os.Getenv("WON_MESH_GAME_PORT"), "opt-in fixed loopback Tribes 2 UDP port")
	gameRelayAddr := flag.String("game-relay", os.Getenv("WON_MESH_GAME_RELAY"), "private game relay multiaddress including peer ID")
	var relayPeers stringFlags
	flag.Var(&relayPeers, "game-relay-peer", "serve as a bounded private relay for this peer ID (repeatable)")
	flag.Parse()
	gamePort, err := parseGamePort(*gamePortText)
	if err != nil {
		fatal(err.Error())
	}
	var gameRelay *peer.AddrInfo
	if *gameRelayAddr != "" {
		infos, err := parseBootstrapPeers([]string{*gameRelayAddr})
		if err != nil || len(infos[0].Addrs) == 0 {
			fatal("game relay must include a dialable address and peer ID")
		}
		for _, addr := range infos[0].Addrs {
			if _, err := addr.ValueForProtocol(ma.P_CIRCUIT); err == nil {
				fatal("game relay cannot itself be a circuit address")
			}
		}
		gameRelay = &infos[0]
	}
	acl := make(gameRelayACL)
	for _, value := range relayPeers {
		id, err := peer.Decode(value)
		if err != nil {
			fatal("invalid game relay peer ID")
		}
		acl[id] = true
	}
	if len(acl) > gameMaxSessions {
		fatal("too many game relay peers")
	}

	if strings.TrimSpace(*stateDir) == "" {
		fatal("--state-dir is required")
	}

	ctx, cancel := signalContext()

	loadKey := loadOrCreateIdentity
	if *requireIdentity {
		loadKey = loadMeshIdentity
	}
	key, err := loadKey(*stateDir)
	if err != nil {
		fatal(err.Error())
	}
	h, err := libp2p.New(
		libp2p.Identity(key),
		libp2p.ListenAddrStrings(*listen),
		libp2p.EnableRelay(),
		libp2p.EnableHolePunching(),
	)
	if err != nil {
		fatal("create libp2p host: " + err.Error())
	}
	defer h.Close()

	if len(acl) != 0 {
		service, err := newGameRelay(h, acl)
		if err != nil {
			fatal("create private game relay: " + err.Error())
		}
		defer service.Close()
	}
	bootstrapPeers, err := parseBootstrapPeers(bootstrap)
	if len(bootstrap) > maxBootstrapPeers {
		fatal("too many bootstrap addresses (maximum 16)")
	}
	if err != nil {
		fatal(err.Error())
	}

	dhtOptions := []dht.Option{
		// The private prefix prevents joining the public IPFS Amino DHT.
		dht.ProtocolPrefix(dhtProtocol),
		dht.Mode(dht.ModeAuto),
	}
	dhtOptions = append(dhtOptions, dht.BootstrapPeers(bootstrapPeers...))
	routingTable, err := dht.New(h, dhtOptions...)
	if err != nil {
		fatal("create DHT: " + err.Error())
	}
	defer routingTable.Close()

	if len(bootstrapPeers) > 0 {
		go func() {
			if err := routingTable.Bootstrap(ctx); err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "DHT bootstrap will retry in background:", err)
			}
		}()
	}

	ps, err := pubsub.NewGossipSub(ctx, h,
		pubsub.WithMessageSigning(true),
		pubsub.WithStrictSignatureVerification(true),
		pubsub.WithMaxMessageSize(maxMessageSize),
	)
	if err != nil {
		fatal("create GossipSub: " + err.Error())
	}
	topic, err := ps.Join(topicName)
	if err != nil {
		fatal("join server-list topic: " + err.Error())
	}
	defer topic.Close()
	sub, err := topic.Subscribe()
	if err != nil {
		fatal("subscribe to server-list topic: " + err.Error())
	}
	defer sub.Cancel()
	defer cancel()

	d := &daemon{
		ctx: ctx, host: h, topic: topic, sub: sub, owner: h.ID().String(),
		profileEnabled: os.Getenv("WON_MESH_COMMUNITY_PROFILES") == "1",
		profileState:   *stateDir, profileServe: make(chan struct{}, 4), profileFetch: make(chan struct{}, 4),
		servers:          make(map[string]serverAdvertisement),
		sequence:         make(map[string]int64),
		local:            make(map[string]localServerLease),
		serverSignatures: make(map[string][]byte),
		serverSeen:       make(map[string]serverWatermark),
		serverSyncSlots:  make(chan struct{}, 4),
		serverSyncServed: make(map[peer.ID]time.Time),
		files:            make(map[string]fileManifest),
		shared:           make(map[string]sharedFile),
		revoked:          make(map[string]time.Time),
		chatSequences:    make(map[string]int64),
		chatRates:        make(map[string]chatRate),
		chatPresence:     make(map[string]chatPresence),
		presenceSeq:      make(map[string]int64),
		localChannels:    make(map[string]bool),
		authPending:      make(map[string]chan command),
		clientAuth:       make(map[string]network.Stream),
		authRates:        make(map[string]chatRate),
		authSlots:        make(chan struct{}, maxAuthStreams),
		transferSlots:    make(chan struct{}, 4),
	}
	d.game = newGameTunnel(ctx, h, gamePort, gameRelay)
	h.SetStreamHandler(fileProtocol, d.handleFileStream)
	h.SetStreamHandler(limitedFileProtocol, d.handleFileStream)
	h.SetStreamHandler(authProtocol, d.handleAuthStream)
	h.SetStreamHandler(serverSyncProtocol, d.serveServerSnapshot)
	if d.profileEnabled {
		h.SetStreamHandler(profileProtocol, d.servePublicProfile)
	}
	addrs := make([]string, 0, len(h.Addrs()))
	for _, addr := range h.Addrs() {
		addrs = append(addrs, fmt.Sprintf("%s/p2p/%s", addr, h.ID()))
	}
	d.emit(output{Type: "ready", PeerID: d.owner, Addrs: addrs, FileDownloadLimit: true})

	for _, info := range bootstrapPeers {
		go d.retryBootstrap(info)
	}
	go d.serverSyncLoop()
	go d.serverLeaseLoop()
	go d.receiveLoop()
	go d.discoveryLoop(routing.NewRoutingDiscovery(routingTable))
	go d.heartbeatLoop()
	d.commandLoop(os.Stdin)
}

type stringFlags []string

func (m *stringFlags) String() string         { return strings.Join(*m, ",") }
func (m *stringFlags) Set(value string) error { *m = append(*m, value); return nil }

type multiaddrFlags []string

func (m *multiaddrFlags) String() string { return strings.Join(*m, ",") }
func (m *multiaddrFlags) Set(value string) error {
	if _, err := ma.NewMultiaddr(value); err != nil {
		return err
	}
	*m = append(*m, value)
	return nil
}

func parseBootstrapPeers(addresses []string) ([]peer.AddrInfo, error) {
	peers := make([]peer.AddrInfo, 0, len(addresses))
	indexes := make(map[peer.ID]int)
	for _, addr := range addresses {
		maddr, err := ma.NewMultiaddr(addr)
		if err != nil {
			return nil, fmt.Errorf("invalid bootstrap address %q: %w", addr, err)
		}
		info, err := peer.AddrInfoFromP2pAddr(maddr)
		if err != nil {
			return nil, fmt.Errorf("bootstrap address must include /p2p/<peer-id>: %w", err)
		}
		if len(info.Addrs) == 0 {
			return nil, fmt.Errorf("bootstrap address must include a dialable address")
		}
		if i, exists := indexes[info.ID]; exists {
			peers[i].Addrs = append(peers[i].Addrs, info.Addrs...)
		} else {
			indexes[info.ID] = len(peers)
			peers = append(peers, *info)
		}
	}
	return peers, nil
}

func (d *daemon) receiveLoop() {
	for {
		msg, err := d.sub.Next(d.ctx)
		if err != nil {
			if d.ctx.Err() == nil {
				d.emit(output{Type: "error", Error: "GossipSub receive: " + err.Error()})
			}
			return
		}
		var envelope wireMessage
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			continue
		}
		if envelope.Type == "file_manifest" {
			d.receiveManifest(msg.GetFrom().String(), envelope.File)
			continue
		}
		if envelope.Type == "file_revoke" {
			d.receiveRevoke(msg.GetFrom().String(), envelope.SHA256, envelope.Sequence)
			continue
		}
		if envelope.Type == "chat_message" {
			d.receiveChat(msg.GetFrom().String(), envelope.Chat)
			continue
		}
		if envelope.Type == "chat_presence" {
			d.receivePresence(msg.GetFrom().String(), envelope.Presence)
			continue
		}
		if envelope.Type != "server_advertisement" {
			continue
		}
		d.receiveServer(envelope.Server, envelope.ServerSignature, msg.GetFrom().String())
	}
}

func (d *daemon) receiveManifest(signer string, manifest fileManifest) {
	if manifest.Owner != signer || !validFileManifest(manifest, time.Now()) {
		return
	}
	key := manifest.Owner + "/" + manifest.SHA256
	d.mu.Lock()
	if manifest.Sequence <= d.sequence["file/"+key] {
		d.mu.Unlock()
		return
	}
	if _, exists := d.files[key]; !exists {
		ownerCount := 0
		for _, current := range d.files {
			if current.Owner == manifest.Owner {
				ownerCount++
			}
		}
		if ownerCount >= maxFilesPerOwner || len(d.files) >= maxSharedFiles {
			d.mu.Unlock()
			return
		}
	}
	d.sequence["file/"+key] = manifest.Sequence
	delete(d.revoked, key)
	d.files[key] = manifest
	d.mu.Unlock()
	d.emit(output{Type: "file_manifest", File: &manifest})
}

func (d *daemon) receiveRevoke(signer, hash string, sequence int64) {
	if signer == "" || !validHash(hash) || sequence <= 0 {
		return
	}
	key := signer + "/" + hash
	d.mu.Lock()
	if sequence <= d.sequence["file/"+key] {
		d.mu.Unlock()
		return
	}
	d.sequence["file/"+key] = sequence
	delete(d.files, key)
	d.revoked[key] = time.Now().Add(time.Duration(maxTTLSeconds) * time.Second)
	d.mu.Unlock()
	d.emit(output{Type: "file_unshared", Owner: signer, Hash: hash})
}

func (d *daemon) receiveChat(signer string, chat chatMessage) {
	now := time.Now()
	if signer == d.owner || chat.Owner != signer || !validChatMessage(chat, now) {
		return
	}
	d.mu.Lock()
	if _, known := d.chatSequences[signer]; !known && len(d.chatSequences) >= maxChatPeers {
		d.mu.Unlock()
		return
	}
	if chat.Sequence <= d.chatSequences[signer] {
		d.mu.Unlock()
		return
	}
	rate := d.chatRates[signer]
	if now.Sub(rate.started) < 0 || now.Sub(rate.started) >= 10*time.Second {
		rate = chatRate{started: now}
	}
	if rate.count >= 20 {
		d.mu.Unlock()
		return
	}
	rate.count++
	d.chatRates[signer] = rate
	d.chatSequences[signer] = chat.Sequence
	d.mu.Unlock()
	d.emit(output{Type: "chat_message", Owner: signer, Command: chat.Command, Channel: chat.Channel, Text: chat.Text})
}

func (d *daemon) handleAuthStream(stream network.Stream) {
	defer stream.Close()
	select {
	case d.authSlots <- struct{}{}:
		defer func() { <-d.authSlots }()
	default:
		_ = writeAuthJSON(stream, map[string]any{"ok": false, "error": "authentication capacity is full"})
		return
	}
	remote := stream.Conn().RemotePeer().String()
	if !d.allowAuthRequest(remote) {
		_ = writeAuthJSON(stream, map[string]any{"ok": false, "error": "authentication rate limit exceeded"})
		return
	}
	_ = stream.SetDeadline(time.Now().Add(30 * time.Second))
	scanner := bufio.NewScanner(stream)
	scanner.Buffer(make([]byte, 1024), maxAuthMessageSize)
	if !scanner.Scan() {
		return
	}
	var request struct {
		Op          string `json:"op"`
		Certificate string `json:"certificate"`
		ClientNonce string `json:"client_nonce"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &request); err != nil || request.Op != "begin" ||
		len(request.Certificate) == 0 || len(request.Certificate) > 20_000 || !validAuthNonce(request.ClientNonce) {
		_ = writeAuthJSON(stream, map[string]any{"ok": false, "error": "invalid authentication request"})
		return
	}
	beginRequestID, err := d.requestAuthIPC(output{
		Type: "mesh_auth_begin_request", Owner: remote,
		Certificate: request.Certificate, ClientNonce: request.ClientNonce,
	})
	if err != nil {
		_ = writeAuthJSON(stream, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	if beginRequestID.Error != "" || beginRequestID.ChallengeID == "" || beginRequestID.Ciphertext == "" {
		detail := beginRequestID.Error
		if detail == "" {
			detail = "could not create authentication challenge"
		}
		_ = writeAuthJSON(stream, map[string]any{"ok": false, "error": detail})
		return
	}
	challenge := map[string]any{
		"ok": true, "challenge_id": beginRequestID.ChallengeID,
		"server_peer_id": beginRequestID.ServerPeerID, "client_nonce": request.ClientNonce,
		"server_nonce": beginRequestID.ServerNonce, "ciphertext": beginRequestID.Ciphertext,
	}
	if err := writeAuthJSON(stream, challenge); err != nil {
		return
	}
	if !scanner.Scan() {
		return
	}
	var response struct {
		Op          string `json:"op"`
		ChallengeID string `json:"challenge_id"`
		Proof       string `json:"proof"`
	}
	if err := json.Unmarshal(scanner.Bytes(), &response); err != nil || response.Op != "complete" ||
		response.ChallengeID != beginRequestID.ChallengeID || len(response.Proof) == 0 || len(response.Proof) > 4096 {
		_ = writeAuthJSON(stream, map[string]any{"ok": false, "error": "invalid authentication response"})
		return
	}
	completeRequest, err := d.requestAuthIPC(output{
		Type: "mesh_auth_complete_request", Owner: remote,
		ChallengeID: response.ChallengeID, Response: response.Proof,
	})
	if err != nil || !completeRequest.Authenticated {
		detail := completeRequest.Error
		if detail == "" {
			detail = "identity proof failed"
		}
		_ = writeAuthJSON(stream, map[string]any{"ok": false, "error": detail})
		return
	}
	_ = writeAuthJSON(stream, map[string]any{
		"ok": true, "username": completeRequest.Username,
		"guid": completeRequest.GUID, "fingerprint": completeRequest.Fingerprint,
	})
}

// A client-side proof is split across two local IPC commands so a hook can
// produce its private-key response without ever giving that key to wonemu.
func (d *daemon) clientAuthBegin(cmd command) {
	result := output{Type: "mesh_auth_client_challenge", RequestID: cmd.RequestID}
	remote, err := peer.Decode(cmd.Owner)
	if err != nil || cmd.Certificate == "" || len(cmd.Certificate) > 20_000 || !validAuthNonce(cmd.ClientNonce) {
		result.Error = "invalid mesh authentication target or identity"
		d.emit(result)
		return
	}
	stream, err := d.host.NewStream(d.ctx, remote, authProtocol)
	if err != nil {
		result.Error = "connect to mesh authentication peer: " + err.Error()
		d.emit(result)
		return
	}
	_ = stream.SetDeadline(time.Now().Add(30 * time.Second))
	if err = writeAuthJSON(stream, map[string]any{"op": "begin", "certificate": cmd.Certificate, "client_nonce": cmd.ClientNonce}); err != nil {
		_ = stream.Close()
		result.Error = "send mesh authentication request: " + err.Error()
		d.emit(result)
		return
	}
	var challenge struct {
		OK           bool   `json:"ok"`
		Error        string `json:"error"`
		ServerPeerID string `json:"server_peer_id"`
		ClientNonce  string `json:"client_nonce"`
		ServerNonce  string `json:"server_nonce"`
		Ciphertext   string `json:"ciphertext"`
	}
	if err = readAuthJSON(stream, &challenge); err != nil || !challenge.OK || challenge.ServerPeerID != cmd.Owner || challenge.ClientNonce != cmd.ClientNonce || !validAuthNonce(challenge.ServerNonce) || len(challenge.Ciphertext) == 0 || len(challenge.Ciphertext) > 8192 {
		_ = stream.Close()
		result.Error = challenge.Error
		if result.Error == "" {
			result.Error = "invalid mesh authentication challenge"
		}
		d.emit(result)
		return
	}
	var idBytes [16]byte
	if _, err = io.ReadFull(rand.Reader, idBytes[:]); err != nil {
		_ = stream.Close()
		result.Error = "create mesh authentication state: " + err.Error()
		d.emit(result)
		return
	}
	result.ChallengeID = hex.EncodeToString(idBytes[:])
	result.ServerPeerID, result.ServerNonce, result.Ciphertext = challenge.ServerPeerID, challenge.ServerNonce, challenge.Ciphertext
	d.authMu.Lock()
	if len(d.clientAuth) >= maxPendingAuth {
		d.authMu.Unlock()
		_ = stream.Close()
		result.Error = "too many pending mesh authentication requests"
		d.emit(result)
		return
	}
	d.clientAuth[result.ChallengeID] = stream
	d.authMu.Unlock()
	time.AfterFunc(30*time.Second, func() {
		d.authMu.Lock()
		if d.clientAuth[result.ChallengeID] == stream {
			delete(d.clientAuth, result.ChallengeID)
			d.authMu.Unlock()
			_ = stream.Close()
			return
		}
		d.authMu.Unlock()
	})
	d.emit(result)
}

func (d *daemon) clientAuthComplete(cmd command) {
	result := output{Type: "mesh_auth_client_result", RequestID: cmd.RequestID}
	d.authMu.Lock()
	stream := d.clientAuth[cmd.ChallengeID]
	delete(d.clientAuth, cmd.ChallengeID)
	d.authMu.Unlock()
	if stream == nil || len(cmd.Proof) == 0 || len(cmd.Proof) > 4096 {
		result.Error = "unknown mesh authentication challenge or invalid proof"
		d.emit(result)
		return
	}
	defer stream.Close()
	if err := writeAuthJSON(stream, map[string]any{"op": "complete", "challenge_id": cmd.ChallengeID, "proof": cmd.Proof}); err != nil {
		result.Error = "send mesh authentication proof: " + err.Error()
		d.emit(result)
		return
	}
	var answer struct {
		OK          bool   `json:"ok"`
		Error       string `json:"error"`
		Username    string `json:"username"`
		GUID        string `json:"guid"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := readAuthJSON(stream, &answer); err != nil {
		result.Error = "read mesh authentication result: " + err.Error()
	} else if !answer.OK {
		result.Error = answer.Error
	} else {
		result.Authenticated, result.Username, result.GUID, result.Fingerprint = true, answer.Username, answer.GUID, answer.Fingerprint
	}
	d.emit(result)
}

func readAuthJSON(reader io.Reader, target any) error {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 1024), maxAuthMessageSize)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	return json.Unmarshal(scanner.Bytes(), target)
}

func (d *daemon) allowAuthRequest(peerID string) bool {
	now := time.Now()
	d.authMu.Lock()
	defer d.authMu.Unlock()
	if _, exists := d.authRates[peerID]; !exists && len(d.authRates) >= maxChatPeers {
		return false
	}
	rate := d.authRates[peerID]
	if now.Sub(rate.started) < 0 || now.Sub(rate.started) >= time.Minute {
		rate = chatRate{started: now}
	}
	if rate.count >= maxAuthPerPeer {
		return false
	}
	rate.count++
	d.authRates[peerID] = rate
	return true
}

func (d *daemon) requestAuthIPC(event output) (command, error) {
	var idBytes [16]byte
	if _, err := io.ReadFull(rand.Reader, idBytes[:]); err != nil {
		return command{}, err
	}
	id := hex.EncodeToString(idBytes[:])
	event.RequestID = id
	result := make(chan command, 1)
	d.authMu.Lock()
	if len(d.authPending) >= maxPendingAuth {
		d.authMu.Unlock()
		return command{}, errors.New("too many pending mesh authentication requests")
	}
	d.authPending[id] = result
	d.authMu.Unlock()
	defer func() {
		d.authMu.Lock()
		delete(d.authPending, id)
		d.authMu.Unlock()
	}()
	d.emit(event)
	select {
	case response := <-result:
		return response, nil
	case <-d.ctx.Done():
		return command{}, errors.New("mesh sidecar is stopping")
	case <-time.After(10 * time.Second):
		return command{}, errors.New("mesh authentication request timed out")
	}
}

func validAuthNonce(nonce string) bool {
	if len(nonce) != 64 {
		return false
	}
	decoded, err := hex.DecodeString(nonce)
	if err != nil {
		return false
	}
	for _, value := range decoded {
		if value != 0 {
			return true
		}
	}
	return false
}

func writeAuthJSON(writer io.Writer, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	_, err = writer.Write(encoded)
	return err
}

func (d *daemon) receivePresence(signer string, presence chatPresence) {
	now := time.Now()
	if signer == d.owner || presence.Owner != signer || !validChatPresence(presence, now) || presence.ExpiresAt <= now.Unix() {
		return
	}
	presence.Channel = strings.ToLower(presence.Channel)
	key := signer + "/" + presence.Channel
	d.mu.Lock()
	if _, exists := d.presenceSeq[key]; !exists {
		if len(d.presenceSeq) >= maxPresenceRecords {
			d.mu.Unlock()
			return
		}
		ownerRecords := 0
		prefix := signer + "/"
		for existing := range d.presenceSeq {
			if strings.HasPrefix(existing, prefix) {
				ownerRecords++
			}
		}
		if ownerRecords >= maxPresencePerOwner {
			d.mu.Unlock()
			return
		}
	}
	if presence.Sequence <= d.presenceSeq[key] {
		d.mu.Unlock()
		return
	}
	d.presenceSeq[key] = presence.Sequence
	if presence.Online {
		d.chatPresence[key] = presence
	} else {
		delete(d.chatPresence, key)
	}
	d.mu.Unlock()
	d.emit(output{Type: "chat_presence", Owner: signer, Channel: presence.Channel, Online: presence.Online})
}

func (d *daemon) publishPresence(channel string, online bool) error {
	now := time.Now()
	channel = strings.ToLower(channel)
	presence := chatPresence{
		Version: 1, Owner: d.owner, Channel: channel, Online: online,
		Sequence: now.UnixNano(), IssuedAt: now.Unix(), ExpiresAt: now.Unix() + chatPresenceTTL,
	}
	if !validChatPresence(presence, now) {
		return errors.New("invalid channel name")
	}
	encoded, err := json.Marshal(wireMessage{Type: "chat_presence", Presence: presence})
	if err != nil {
		return err
	}
	if err := d.topic.Publish(d.ctx, encoded); err != nil {
		return fmt.Errorf("publish channel presence: %w", err)
	}
	return nil
}

func (d *daemon) sendChat(command, channel, text string) error {
	now := time.Now()
	chat := chatMessage{
		Version: 1, Owner: d.owner, Command: command, Channel: channel, Text: text,
		Sequence: now.UnixNano(), IssuedAt: now.Unix(),
	}
	if !validChatMessage(chat, now) {
		return errors.New("invalid mesh chat command, channel, or message")
	}
	d.mu.Lock()
	rate := d.chatRates[d.owner]
	if now.Sub(rate.started) < 0 || now.Sub(rate.started) >= 10*time.Second {
		rate = chatRate{started: now}
	}
	if rate.count >= 20 {
		d.mu.Unlock()
		return errors.New("mesh chat rate limit exceeded")
	}
	rate.count++
	d.chatRates[d.owner] = rate
	d.mu.Unlock()
	encoded, err := json.Marshal(wireMessage{Type: "chat_message", Chat: chat})
	if err != nil {
		return err
	}
	if err := d.topic.Publish(d.ctx, encoded); err != nil {
		return fmt.Errorf("publish mesh chat: %w", err)
	}
	return nil
}

func (d *daemon) discoveryLoop(discovery *routing.RoutingDiscovery) {
	for {
		if d.ctx.Err() != nil {
			return
		}
		if len(d.host.Network().Peers()) > 0 {
			_, _ = discovery.Advertise(d.ctx, discoveryNS)
			peers, err := discovery.FindPeers(d.ctx, discoveryNS)
			if err == nil {
				for info := range peers {
					if info.ID == d.host.ID() || len(info.Addrs) == 0 {
						continue
					}
					connectCtx, cancel := context.WithTimeout(d.ctx, 8*time.Second)
					_ = d.host.Connect(connectCtx, info)
					cancel()
				}
			}
		}
		select {
		case <-d.ctx.Done():
			return
		case <-time.After(90 * time.Second):
		}
	}
}

func (d *daemon) heartbeatLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			d.mu.Lock()
			channels := make([]string, 0, len(d.localChannels))
			for channel := range d.localChannels {
				channels = append(channels, channel)
			}
			d.mu.Unlock()
			for _, channel := range channels {
				if err := d.publishPresence(channel, true); err != nil {
					d.emit(output{Type: "error", Error: "refresh mesh presence: " + err.Error()})
				}
			}
			d.filePublishMu.Lock()
			d.mu.Lock()
			shared := make([]sharedFile, 0, len(d.shared))
			for _, file := range d.shared {
				shared = append(shared, file)
			}
			d.mu.Unlock()
			for _, file := range shared {
				if err := d.publishFile(file); err != nil {
					d.emit(output{Type: "error", Error: "refresh file manifest: " + err.Error()})
				}
			}
			d.filePublishMu.Unlock()
			d.expire()
		}
	}
}

func (d *daemon) commandLoop(input io.Reader) {
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 4096), maxMessageSize)
	lines := make(chan []byte)
	scanErr := make(chan error, 1)
	go func() {
		defer close(lines)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			select {
			case lines <- line:
			case <-d.ctx.Done():
				return
			}
		}
		scanErr <- scanner.Err()
	}()
	for {
		var line []byte
		var ok bool
		select {
		case <-d.ctx.Done():
			return
		case line, ok = <-lines:
			if !ok {
				if err := <-scanErr; err != nil {
					d.emit(output{Type: "error", Error: "read command stream: " + err.Error()})
				}
				return
			}
		}
		var cmd command
		if err := json.Unmarshal(line, &cmd); err != nil {
			d.emit(output{Type: "error", Error: "invalid command JSON: " + err.Error()})
			continue
		}
		switch cmd.Op {
		case "mesh_auth_begin_result", "mesh_auth_complete_result":
			d.authMu.Lock()
			pending := d.authPending[cmd.RequestID]
			delete(d.authPending, cmd.RequestID)
			d.authMu.Unlock()
			if pending != nil {
				pending <- cmd
			}
		case "mesh_auth_client_begin":
			d.clientAuthBegin(cmd)
		case "mesh_auth_client_complete":
			d.clientAuthComplete(cmd)
		case "mesh_game_tunnel_open", "mesh_game_tunnel_close":
			// Keep the IPC reader available for proof and auth commands while
			// a game path is negotiating, but bound the number of opens.
			d.handleGameTunnelCommand(cmd)
		case "mesh_game_tunnel_status":
			d.emit(output{Type: "mesh_game_tunnel_status_result", RequestID: cmd.RequestID,
				ReservedUntil: d.game.reservationExpiry()})
		case "mesh_identity_public":
			pub := d.host.Peerstore().PubKey(d.host.ID())
			encoded, err := crypto.MarshalPublicKey(pub)
			if err != nil {
				d.emit(output{Type: "mesh_identity_public_result", RequestID: cmd.RequestID, Error: err.Error()})
			} else {
				d.emit(output{Type: "mesh_identity_public_result", RequestID: cmd.RequestID,
					PeerID: d.owner, PublicKey: base64.RawStdEncoding.EncodeToString(encoded)})
			}
		case "mesh_identity_sign":
			if !validGameIdentityTranscript(cmd.Transcript, d.owner) {
				d.emit(output{Type: "mesh_identity_sign_result", RequestID: cmd.RequestID, Error: "invalid game identity transcript or signing peer"})
				break
			}
			priv := d.host.Peerstore().PrivKey(d.host.ID())
			if priv == nil || priv.Type() != cryptopb.KeyType_Ed25519 {
				d.emit(output{Type: "mesh_identity_sign_result", RequestID: cmd.RequestID, Error: "mesh Ed25519 private key unavailable"})
				break
			}
			sig, err := priv.Sign([]byte(cmd.Transcript))
			if err != nil {
				d.emit(output{Type: "mesh_identity_sign_result", RequestID: cmd.RequestID, Error: err.Error()})
			} else {
				d.emit(output{Type: "mesh_identity_sign_result", RequestID: cmd.RequestID,
					PeerID: d.owner, Signature: base64.RawStdEncoding.EncodeToString(sig)})
			}
		case "mesh_identity_nonce":
			nonce := make([]byte, 32)
			if _, err := rand.Read(nonce); err != nil {
				d.emit(output{Type: "mesh_identity_nonce_result", RequestID: cmd.RequestID, Error: "secure random generation failed"})
			} else {
				d.emit(output{Type: "mesh_identity_nonce_result", RequestID: cmd.RequestID, Nonce: hex.EncodeToString(nonce)})
			}
		case "mesh_identity_verify":
			valid := verifyGameIdentityProof(cmd.Owner, cmd.PublicKey, cmd.Transcript, cmd.Signature)
			d.emit(output{Type: "mesh_identity_verify_result", RequestID: cmd.RequestID, PeerID: cmd.Owner, Verified: valid})
		case "announce_server":
			if err := d.announce(cmd.Server); err != nil {
				d.emit(output{Type: "error", RequestID: cmd.RequestID, Error: err.Error()})
			}
		case "mesh_public_profile":
			d.requestPublicProfile(cmd)
		case "list_servers":
			d.emit(output{Type: "server_list", RequestID: cmd.RequestID, Servers: d.liveServers()})
		case "share_file":
			manifest, err := d.shareFile(cmd.Path)
			if err != nil {
				d.emit(output{Type: "error", RequestID: cmd.RequestID, Error: "share file: " + err.Error()})
			} else {
				d.emit(output{Type: "file_shared", RequestID: cmd.RequestID, File: &manifest})
			}
		case "list_files":
			d.emit(output{Type: "file_list", RequestID: cmd.RequestID, Files: d.liveFiles()})
		case "unshare_file":
			if err := d.unshareFile(cmd.Hash); err != nil {
				d.emit(output{Type: "error", RequestID: cmd.RequestID, Error: "unshare file: " + err.Error()})
			} else {
				d.emit(output{Type: "file_unshared", RequestID: cmd.RequestID, Owner: d.owner, Hash: cmd.Hash})
			}
		case "fetch_file":
			path, err := d.fetchFile(cmd.Owner, cmd.Hash, cmd.Destination, cmd.DownloadLimitKiB)
			if err != nil {
				d.emit(output{Type: "error", RequestID: cmd.RequestID, Error: "fetch file: " + err.Error()})
			} else {
				d.emit(output{Type: "file_downloaded", RequestID: cmd.RequestID, Path: path})
			}
		case "send_chat":
			if err := d.sendChat(cmd.Command, cmd.Channel, cmd.Text); err != nil {
				d.emit(output{Type: "error", Error: "send chat: " + err.Error()})
			}
		case "join_chat":
			d.mu.Lock()
			d.localChannels[cmd.Channel] = true
			d.mu.Unlock()
			if err := d.publishPresence(cmd.Channel, true); err != nil {
				d.emit(output{Type: "error", Error: "publish mesh presence: " + err.Error()})
			}
		case "part_chat":
			d.mu.Lock()
			delete(d.localChannels, cmd.Channel)
			d.mu.Unlock()
			if err := d.publishPresence(cmd.Channel, false); err != nil {
				d.emit(output{Type: "error", Error: "publish mesh presence: " + err.Error()})
			}
		default:
			d.emit(output{Type: "error", Error: "unknown operation"})
		}
	}
}

func (d *daemon) announce(request serverRequest) error {
	if err := validateServerRequest(request); err != nil {
		return err
	}
	ttl := request.TTLSeconds
	if ttl == 0 {
		ttl = 120
	}
	if ttl < 10 || ttl > maxTTLSeconds {
		return fmt.Errorf("ttl_seconds must be between 10 and %d", maxTTLSeconds)
	}
	request.TTLSeconds = ttl
	key := request.Address
	d.serverPublishMu.Lock()
	defer d.serverPublishMu.Unlock()
	if !request.LeaseOnly {
		if _, known := d.local[key]; !known && len(d.local) >= maxPerOwner {
			return errors.New("too many local server announcements")
		}
	} else {
		delete(d.local, key)
	}
	if err := d.publish(request); err != nil {
		return err
	}
	if !request.LeaseOnly {
		d.local[key] = localServerLease{request, time.Now().Add(serverRefreshInterval(ttl))}
	}
	return nil
}

func (d *daemon) shareFile(path string) (fileManifest, error) {
	if strings.TrimSpace(path) == "" {
		return fileManifest{}, errors.New("path is required")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return fileManifest{}, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return fileManifest{}, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fileManifest{}, errors.New("only regular, non-symlink files can be shared")
	}
	if info.Size() <= 0 || info.Size() > maxFileSize {
		return fileManifest{}, fmt.Errorf("file size must be between 1 byte and %d bytes", maxFileSize)
	}
	name := filepath.Base(path)
	ext := strings.ToLower(filepath.Ext(name))
	if ext != ".rec" && ext != ".ter" {
		return fileManifest{}, errors.New("only .rec and .ter files can be shared")
	}
	if !utf8.ValidString(name) || strings.IndexFunc(name, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return fileManifest{}, errors.New("filename must be valid UTF-8 without control characters")
	}
	file, err := os.Open(path)
	if err != nil {
		return fileManifest{}, err
	}
	openedInfo, statErr := file.Stat()
	if statErr != nil || !os.SameFile(info, openedInfo) || !openedInfo.Mode().IsRegular() {
		file.Close()
		return fileManifest{}, errors.New("file changed before it could be opened safely")
	}
	h := sha256.New()
	readSize, copyErr := io.Copy(h, io.LimitReader(file, maxFileSize+1))
	afterOpen, afterOpenErr := file.Stat()
	afterPath, afterPathErr := os.Lstat(path)
	closeErr := file.Close()
	if copyErr != nil {
		return fileManifest{}, copyErr
	}
	if closeErr != nil {
		return fileManifest{}, closeErr
	}
	if readSize != info.Size() || readSize > maxFileSize {
		return fileManifest{}, errors.New("file changed while it was being indexed")
	}
	if afterOpenErr != nil || afterPathErr != nil || !os.SameFile(info, afterPath) ||
		afterOpen.Size() != openedInfo.Size() || !afterOpen.ModTime().Equal(openedInfo.ModTime()) {
		return fileManifest{}, errors.New("file changed while it was being indexed")
	}
	manifest := fileManifest{
		Version: 1, Owner: d.owner, Name: name, Extension: ext,
		SHA256: hex.EncodeToString(h.Sum(nil)), Size: readSize,
	}
	shared := sharedFile{manifest: manifest, path: path}
	d.filePublishMu.Lock()
	defer d.filePublishMu.Unlock()
	d.mu.Lock()
	if len(d.shared) >= maxFilesPerOwner {
		if _, exists := d.shared[manifest.SHA256]; !exists {
			d.mu.Unlock()
			return fileManifest{}, errors.New("local shared-file limit reached")
		}
	}
	d.mu.Unlock()
	if err := d.publishFile(shared); err != nil {
		return fileManifest{}, err
	}
	d.mu.Lock()
	shared = d.shared[manifest.SHA256]
	d.mu.Unlock()
	return shared.manifest, nil
}

// The caller holds filePublishMu so a refresh cannot undo a local unshare.
func (d *daemon) publishFile(file sharedFile) error {
	now := time.Now()
	key := file.manifest.Owner + "/" + file.manifest.SHA256
	d.mu.Lock()
	file.manifest.Sequence = max(now.UnixNano(), d.sequence["file/"+key]+1)
	d.mu.Unlock()
	file.manifest.IssuedAt = now.Unix()
	file.manifest.ExpiresAt = now.Add(time.Duration(maxTTLSeconds) * time.Second).Unix()
	encoded, err := json.Marshal(wireMessage{Type: "file_manifest", File: file.manifest})
	if err != nil {
		return err
	}
	if err := d.topic.Publish(d.ctx, encoded); err != nil {
		return fmt.Errorf("publish file manifest: %w", err)
	}
	d.mu.Lock()
	delete(d.revoked, key)
	d.shared[file.manifest.SHA256] = file
	d.files[key] = file.manifest
	d.sequence["file/"+key] = file.manifest.Sequence
	d.mu.Unlock()
	d.emit(output{Type: "file_manifest", File: &file.manifest})
	return nil
}

func (d *daemon) unshareFile(hash string) error {
	if !validHash(hash) {
		return errors.New("sha256 must be 64 lowercase hexadecimal characters")
	}
	d.filePublishMu.Lock()
	defer d.filePublishMu.Unlock()
	key := d.owner + "/" + hash
	d.mu.Lock()
	if _, ok := d.shared[hash]; !ok {
		d.mu.Unlock()
		return errors.New("file is not shared by this peer")
	}
	delete(d.shared, hash)
	delete(d.files, key)
	sequence := time.Now().UnixNano()
	if sequence <= d.sequence["file/"+key] {
		sequence = d.sequence["file/"+key] + 1
	}
	d.sequence["file/"+key] = sequence
	d.revoked[key] = time.Now().Add(time.Duration(maxTTLSeconds) * time.Second)
	d.mu.Unlock()
	message, err := json.Marshal(wireMessage{Type: "file_revoke", SHA256: hash, Sequence: sequence})
	if err != nil {
		return err
	}
	if err := d.topic.Publish(d.ctx, message); err != nil {
		return fmt.Errorf("publish unshare notice: %w", err)
	}
	return nil
}

func (d *daemon) liveFiles() []fileManifest {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	result := make([]fileManifest, 0, len(d.files))
	for _, file := range d.files {
		if validFileManifest(file, now) {
			result = append(result, file)
		}
	}
	return result
}

func (d *daemon) fetchFile(owner, hash, destination string, limit int) (string, error) {
	if len(hash) != sha256.Size*2 || strings.ToLower(hash) != hash {
		return "", errors.New("sha256 must be 64 lowercase hexadecimal characters")
	}
	if _, err := hex.DecodeString(hash); err != nil {
		return "", errors.New("sha256 is not valid hexadecimal")
	}
	peerID, err := peer.Decode(owner)
	if err != nil {
		return "", errors.New("owner must be a libp2p peer ID")
	}
	d.mu.Lock()
	manifest, ok := d.files[owner+"/"+hash]
	d.mu.Unlock()
	if !ok || !validFileManifest(manifest, time.Now()) {
		return "", errors.New("file manifest is not available or has expired")
	}
	if err := validateDownloadLimit(limit, manifest.Size); err != nil {
		return "", err
	}
	destination, err = filepath.Abs(destination)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(destination)
	if err != nil {
		return "", fmt.Errorf("open selected destination directory: %w", err)
	}
	defer root.Close()
	finalPath := filepath.Join(destination, manifest.Name)
	if _, err := root.Lstat(manifest.Name); err == nil {
		return "", errors.New("destination file already exists; nothing was overwritten")
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Minute)
	defer cancel()
	proto := fileProtocol
	if limit != 0 {
		proto = limitedFileProtocol
	}
	stream, err := d.host.NewStream(ctx, peerID, proto)
	if err != nil {
		if limit != 0 {
			return "", fmt.Errorf("could not start a limited download; the file owner may need an updated sidecar: %w", err)
		}
		return "", fmt.Errorf("connect to file owner: %w", err)
	}
	defer stream.Close()
	stopReset := context.AfterFunc(ctx, func() { _ = stream.Reset() })
	defer stopReset()
	_ = stream.SetDeadline(time.Now().Add(30 * time.Minute))
	request, _ := json.Marshal(fileStreamRequest{SHA256: hash, LimitKiB: limit})
	if _, err := stream.Write(append(request, '\n')); err != nil {
		return "", err
	}
	reader := bufio.NewReaderSize(stream, 4096)
	header, err := reader.ReadSlice('\n')
	if err != nil || len(header) > 4096 {
		return "", errors.New("file peer returned an invalid response header")
	}
	var response struct {
		LimitKiB int    `json:"limit_kib,omitempty"`
		OK       bool   `json:"ok"`
		Size     int64  `json:"size"`
		SHA256   string `json:"sha256"`
		Error    string `json:"error,omitempty"`
	}
	if err := json.Unmarshal(header, &response); err != nil {
		return "", errors.New("file peer returned malformed response metadata")
	}
	if !response.OK {
		return "", fmt.Errorf("file peer refused transfer: %s", response.Error)
	}
	if response.Size != manifest.Size || response.SHA256 != hash || response.Size <= 0 || response.Size > maxFileSize {
		return "", errors.New("file peer metadata does not match the signed manifest")
	}
	if limit != 0 && response.LimitKiB != limit {
		_ = stream.Reset()
		return "", errors.New("file peer did not confirm the requested download limit")
	}
	var lengthBytes [8]byte
	if _, err := io.ReadFull(reader, lengthBytes[:]); err != nil {
		return "", errors.New("file peer closed before transfer")
	}
	length := binary.BigEndian.Uint64(lengthBytes[:])
	if length != uint64(manifest.Size) {
		return "", errors.New("file peer sent an unexpected content length")
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return "", err
	}
	tempName := ".wonemu-download-" + hex.EncodeToString(suffix[:]) + ".part"
	temp, err := root.OpenFile(tempName, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer root.Remove(tempName)
	h := sha256.New()
	written, copyErr := io.CopyN(io.MultiWriter(temp, h), reader, int64(length))
	if copyErr != nil || written != int64(length) {
		temp.Close()
		return "", errors.New("file transfer was incomplete")
	}
	if hex.EncodeToString(h.Sum(nil)) != hash {
		temp.Close()
		return "", errors.New("downloaded file failed SHA-256 verification")
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return "", err
	}
	if err := temp.Close(); err != nil {
		return "", err
	}
	if err := root.Link(tempName, manifest.Name); err != nil {
		return "", fmt.Errorf("cannot create destination file without overwriting: %w", err)
	}
	return finalPath, nil
}

type fileStreamRequest struct {
	SHA256   string `json:"sha256"`
	LimitKiB int    `json:"limit_kib,omitempty"`
}

func (d *daemon) handleFileStream(stream network.Stream) {
	defer stream.Close()
	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Minute)
	defer cancel()
	_ = stream.SetDeadline(time.Now().Add(30 * time.Minute))
	stopReset := context.AfterFunc(ctx, func() { _ = stream.Reset() })
	defer stopReset()
	select {
	case d.transferSlots <- struct{}{}:
		defer func() { <-d.transferSlots }()
	default:
		_ = json.NewEncoder(stream).Encode(map[string]any{"ok": false, "error": "transfer capacity is full"})
		return
	}
	reader := bufio.NewReaderSize(stream, 4096)
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) > 4096 {
		return
	}
	var request fileStreamRequest
	if json.Unmarshal(line, &request) != nil || len(request.SHA256) != 64 || strings.ToLower(request.SHA256) != request.SHA256 {
		return
	}
	if _, err := hex.DecodeString(request.SHA256); err != nil {
		return
	}
	d.mu.Lock()
	shared, ok := d.shared[request.SHA256]
	d.mu.Unlock()
	if !ok {
		_ = json.NewEncoder(stream).Encode(map[string]any{"ok": false, "error": "file is not shared"})
		return
	}
	limited := stream.Protocol() == limitedFileProtocol
	if limited != (request.LimitKiB != 0) {
		_ = json.NewEncoder(stream).Encode(map[string]any{"ok": false, "error": "download limit does not match the selected file protocol"})
		return
	}
	if err := validateDownloadLimit(request.LimitKiB, shared.manifest.Size); err != nil {
		_ = json.NewEncoder(stream).Encode(map[string]any{"ok": false, "error": err.Error()})
		return
	}
	verified, err := verifiedShareSnapshot(shared, request.SHA256)
	if err != nil {
		_ = json.NewEncoder(stream).Encode(map[string]any{"ok": false, "error": "the shared file changed or is unavailable"})
		return
	}
	defer verified.Close()
	d.mu.Lock()
	current, active := d.shared[request.SHA256]
	d.mu.Unlock()
	if !active || current.path != shared.path {
		_ = json.NewEncoder(stream).Encode(map[string]any{"ok": false, "error": "file is not shared"})
		return
	}
	size := shared.manifest.Size
	response := map[string]any{"ok": true, "size": size, "sha256": request.SHA256}
	if limited {
		response["limit_kib"] = request.LimitKiB
	}
	if err := json.NewEncoder(stream).Encode(response); err != nil {
		return
	}
	var lengthBytes [8]byte
	binary.BigEndian.PutUint64(lengthBytes[:], uint64(size))
	if _, err := stream.Write(lengthBytes[:]); err != nil {
		return
	}
	_, _ = copySharedFile(ctx, stream, verified, size, request.LimitKiB)
}

// Stage the exact verified bytes in a private, unlinked file. A writable
// original must not be able to change between validation and transmission.
func verifiedShareSnapshot(shared sharedFile, hash string) (*os.File, error) {
	info, err := os.Lstat(shared.path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != shared.manifest.Size ||
		info.Size() <= 0 || info.Size() > maxFileSize {
		return nil, errors.New("not the original shared file size")
	}
	original, err := os.Open(shared.path)
	if err != nil {
		return nil, err
	}
	defer original.Close()
	opened, err := original.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() != info.Size() {
		return nil, errors.New("shared file changed before opening")
	}
	temp, err := os.CreateTemp("", ".wonemu-upload-*.part")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(temp.Name()); err != nil {
		temp.Close()
		_ = os.Remove(temp.Name())
		return nil, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(temp, h), io.LimitReader(original, info.Size()+1))
	if err != nil || n != info.Size() || hex.EncodeToString(h.Sum(nil)) != hash {
		temp.Close()
		return nil, errors.New("shared file changed after it was indexed")
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		temp.Close()
		return nil, err
	}
	return temp, nil
}

func advertisementID(owner, address string) string {
	addressHash := sha256.Sum256([]byte(owner + "\x00" + address))
	return hex.EncodeToString(addressHash[:16])
}

// The caller serializes local updates and lease refreshes.
func (d *daemon) publish(request serverRequest) error {
	at := time.Now()
	now := at.Unix()
	ad := serverAdvertisement{
		Version: 1, Owner: d.owner, ServerID: advertisementID(d.owner, request.Address), Address: request.Address,
		GameType: request.GameType, MissionType: request.MissionType,
		PlayerCount: request.PlayerCount, MaxPlayers: request.MaxPlayers,
		Sequence: at.UnixNano(), IssuedAt: now, ExpiresAt: now + request.TTLSeconds,
	}
	key := ad.Owner + "/" + ad.ServerID
	d.mu.Lock()
	if current, exists := d.serverSeen[key]; exists {
		ad.Sequence = max(ad.Sequence, current.sequence+1)
	} else if !d.roomForServerLocked(ad.Owner) {
		d.mu.Unlock()
		return errors.New("server advertisement capacity reached")
	}
	sig, err := signServerRecord(d.host.Peerstore().PrivKey(d.host.ID()), ad)
	if err != nil {
		d.mu.Unlock()
		return err
	}
	d.rememberServerLocked(key, ad, at)
	d.serverSignatures[key] = sig
	d.mu.Unlock()
	d.emit(output{Type: "server_advertisement", Server: &ad})
	encoded, err := json.Marshal(wireMessage{Type: "server_advertisement", Server: ad, ServerSignature: sig})
	if err != nil {
		return err
	}
	if err := d.topic.Publish(d.ctx, encoded); err != nil {
		return fmt.Errorf("publish server advertisement: %w", err)
	}
	return nil
}

func validateServerRequest(r serverRequest) error {
	host, portText, err := net.SplitHostPort(r.Address)
	if err != nil || host == "" {
		return errors.New("address must be IPv4:port")
	}
	if ip := net.ParseIP(host); ip == nil || ip.To4() == nil {
		return errors.New("address must use a dotted IPv4 host")
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != portText {
		return errors.New("address port must be canonical decimal between 1 and 65535")
	}
	if r.MaxPlayers > 256 || r.PlayerCount > r.MaxPlayers {
		return errors.New("invalid player counts")
	}
	if len(r.GameType) > 128 || len(r.MissionType) > 128 {
		return errors.New("game_type and mission_type are limited to 128 bytes")
	}
	return nil
}

func validAdvertisement(ad serverAdvertisement, now time.Time) bool {
	if ad.Version != 1 || ad.Owner == "" || ad.ServerID == "" ||
		ad.Sequence <= 0 || ad.ExpiresAt <= now.Unix() ||
		ad.IssuedAt > now.Add(30*time.Second).Unix() ||
		ad.ExpiresAt-ad.IssuedAt < 10 || ad.ExpiresAt-ad.IssuedAt > maxTTLSeconds ||
		ad.PlayerCount > ad.MaxPlayers || ad.MaxPlayers > 256 ||
		len(ad.GameType) > 128 || len(ad.MissionType) > 128 {
		return false
	}
	return validateServerRequest(serverRequest{
		Address: ad.Address, GameType: ad.GameType, MissionType: ad.MissionType,
		PlayerCount: ad.PlayerCount, MaxPlayers: ad.MaxPlayers,
	}) == nil
}

func (d *daemon) liveServers() []serverAdvertisement {
	now := time.Now()
	d.mu.Lock()
	defer d.mu.Unlock()
	result := make([]serverAdvertisement, 0, len(d.servers))
	for _, ad := range d.servers {
		if validAdvertisement(ad, now) {
			result = append(result, ad)
		}
	}
	return result
}

func (d *daemon) expire() {
	now := time.Now()
	var expiredPresence []chatPresence
	d.mu.Lock()
	for key, file := range d.files {
		if !validFileManifest(file, now) {
			delete(d.files, key)
			delete(d.sequence, "file/"+key)
		}
	}
	for key, expires := range d.revoked {
		if !time.Now().Before(expires) {
			delete(d.revoked, key)
			delete(d.sequence, "file/"+key)
		}
	}
	for owner, rate := range d.chatRates {
		if now.Sub(rate.started) > 10*time.Minute {
			delete(d.chatRates, owner)
			delete(d.chatSequences, owner)
		}
	}
	for key, presence := range d.chatPresence {
		if presence.ExpiresAt <= now.Unix() {
			delete(d.chatPresence, key)
			expiredPresence = append(expiredPresence, presence)
		}
	}
	d.mu.Unlock()
	d.authMu.Lock()
	for peerID, rate := range d.authRates {
		if now.Sub(rate.started) > 10*time.Minute {
			delete(d.authRates, peerID)
		}
	}
	d.authMu.Unlock()
	for _, presence := range expiredPresence {
		d.emit(output{Type: "chat_presence", Owner: presence.Owner, Channel: presence.Channel, Online: false})
	}
}

func validChatPresence(presence chatPresence, now time.Time) bool {
	if presence.Version != 1 || presence.Owner == "" || len(presence.Owner) > 256 ||
		len(presence.Channel) < 2 || len(presence.Channel) > 64 || presence.Channel[0] != '#' ||
		presence.Sequence <= 0 || presence.IssuedAt < now.Add(-120*time.Second).Unix() ||
		presence.IssuedAt > now.Add(30*time.Second).Unix() ||
		presence.ExpiresAt-presence.IssuedAt < 10 || presence.ExpiresAt-presence.IssuedAt > chatPresenceTTL {
		return false
	}
	for _, ch := range presence.Channel[1:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			strings.ContainsRune("-_[]{}|^`", ch)) {
			return false
		}
	}
	return true
}

func validChatMessage(chat chatMessage, now time.Time) bool {
	if chat.Version != 1 || chat.Owner == "" || len(chat.Owner) > 256 || chat.Sequence <= 0 ||
		(chat.Command != "PRIVMSG" && chat.Command != "NOTICE") ||
		len(chat.Channel) < 2 || len(chat.Channel) > 64 ||
		chat.Channel[0] != '#' ||
		len(chat.Text) == 0 || len(chat.Text) > 400 || chat.Text[0] != ':' || !utf8.ValidString(chat.Text) ||
		strings.IndexFunc(chat.Text, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return false
	}
	for _, ch := range chat.Channel[1:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' ||
			strings.ContainsRune("-_[]{}|^`", ch)) {
			return false
		}
	}
	if chat.IssuedAt < now.Add(-120*time.Second).Unix() || chat.IssuedAt > now.Add(30*time.Second).Unix() {
		return false
	}
	start := chat.IssuedAt * int64(time.Second)
	return chat.Sequence >= start && chat.Sequence < start+int64(time.Second)
}

func validHash(hash string) bool {
	if len(hash) != sha256.Size*2 || strings.ToLower(hash) != hash {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

func validFileManifest(file fileManifest, now time.Time) bool {
	if file.Version != 1 || file.Owner == "" || file.Sequence <= 0 ||
		file.Size <= 0 || file.Size > maxFileSize ||
		file.ExpiresAt <= now.Unix() || file.IssuedAt > now.Add(30*time.Second).Unix() ||
		file.ExpiresAt-file.IssuedAt < 10 || file.ExpiresAt-file.IssuedAt > maxTTLSeconds ||
		len(file.Name) == 0 || len(file.Name) > 255 || !utf8.ValidString(file.Name) ||
		strings.IndexFunc(file.Name, func(r rune) bool { return r < 32 || r == 127 }) >= 0 ||
		strings.ContainsAny(file.Name, "/\\\x00") ||
		filepath.Base(file.Name) != file.Name || strings.ToLower(filepath.Ext(file.Name)) != file.Extension ||
		(file.Extension != ".rec" && file.Extension != ".ter") {
		return false
	}
	if len(file.SHA256) != sha256.Size*2 || strings.ToLower(file.SHA256) != file.SHA256 {
		return false
	}
	_, err := hex.DecodeString(file.SHA256)
	return err == nil
}

func (d *daemon) emit(value output) {
	d.outMu.Lock()
	defer d.outMu.Unlock()
	_ = json.NewEncoder(os.Stdout).Encode(value)
}

func fatal(message string) {
	fmt.Fprintln(os.Stderr, message)
	os.Exit(1)
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}
