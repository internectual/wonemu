package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto"
	cryptopb "github.com/libp2p/go-libp2p/core/crypto/pb"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
)

const (
	serverSyncProtocol  = protocol.ID("/wonemu/server-sync/1.0.0")
	serverRecordDomain  = "wonemu-server-record-v1\n"
	maxServerRecordSize = 4096
	maxBootstrapPeers   = 16
)

type signedServerRecord struct {
	Server    serverAdvertisement `json:"server"`
	Signature []byte              `json:"signature"`
}

type localServerLease struct {
	request   serverRequest
	refreshAt time.Time
}

type serverWatermark struct {
	owner       string
	sequence    int64
	forgetAfter time.Time
}

func serverRecordBytes(ad serverAdvertisement) []byte {
	// A fixed struct, not arbitrary input JSON. The stream and gossip both
	// verify this exact domain-separated representation.
	encoded, _ := json.Marshal(ad)
	return append([]byte(serverRecordDomain), encoded...)
}

func verifyServerRecord(ad serverAdvertisement, signature []byte) bool {
	if len(signature) != 64 {
		return false
	}
	owner, err := peer.Decode(ad.Owner)
	if err != nil || owner.String() != ad.Owner {
		return false
	}
	key, err := owner.ExtractPublicKey()
	if err != nil || key.Type() != cryptopb.KeyType_Ed25519 {
		return false
	}
	ok, err := key.Verify(serverRecordBytes(ad), signature)
	return err == nil && ok
}

func signServerRecord(key crypto.PrivKey, ad serverAdvertisement) ([]byte, error) {
	if key.Type() != cryptopb.KeyType_Ed25519 {
		return nil, errors.New("mesh server records require an Ed25519 identity")
	}
	return key.Sign(serverRecordBytes(ad))
}

func (d *daemon) receiveServer(ad serverAdvertisement, sig []byte, gossipAuthor string) {
	now := time.Now()
	if ad.Owner == d.owner || !validAdvertisement(ad, now) ||
		(gossipAuthor != "" && ad.Owner != gossipAuthor) {
		return
	}
	// Legacy messages are still accepted, but only directly from GossipSub,
	// whose original author signature it already checked. Unsigned records
	// must never be brokered in snapshots.
	if (len(sig) != 0 || gossipAuthor == "") &&
		(ad.ServerID != advertisementID(ad.Owner, ad.Address) || !verifyServerRecord(ad, sig)) {
		return
	}
	key := ad.Owner + "/" + ad.ServerID
	d.mu.Lock()
	defer d.mu.Unlock()
	if current, exists := d.serverSeen[key]; exists {
		if ad.Sequence <= current.sequence {
			return
		}
	} else if !d.roomForServerLocked(ad.Owner) {
		return
	}
	d.rememberServerLocked(key, ad, now)
	if len(sig) != 0 {
		d.serverSignatures[key] = sig
	} else {
		delete(d.serverSignatures, key)
	}
	// Serialize admission and IPC delivery, so an older lease cannot replace
	// a more recent one in the adapter if gossip and sync race.
	d.emit(output{Type: "server_advertisement", Server: &ad})
}

func (d *daemon) rememberServerLocked(key string, ad serverAdvertisement, now time.Time) {
	d.servers[key] = ad
	// A newer record can shorten the lease. Keep its sequence long enough
	// that an older, longer lease from a partition cannot resurrect the row.
	d.serverSeen[key] = serverWatermark{ad.Owner, ad.Sequence, now.Add((maxTTLSeconds + 30) * time.Second)}
}

func (d *daemon) roomForServerLocked(owner string) bool {
	ownerCount := 0
	for _, current := range d.serverSeen {
		if current.owner == owner {
			ownerCount++
		}
	}
	return ownerCount < maxPerOwner && len(d.serverSeen) < maxAdvertisements
}

func (d *daemon) serveServerSnapshot(stream network.Stream) {
	select {
	case d.serverSyncSlots <- struct{}{}:
		defer func() { <-d.serverSyncSlots }()
	default:
		_ = stream.Reset()
		return
	}
	defer stream.Close()
	_ = stream.SetWriteDeadline(time.Now().Add(4 * time.Second))
	now := time.Now()
	d.mu.Lock()
	remote := stream.Conn().RemotePeer()
	for id, next := range d.serverSyncServed {
		if !now.Before(next) {
			delete(d.serverSyncServed, id)
		}
	}
	if _, served := d.serverSyncServed[remote]; served || len(d.serverSyncServed) >= 256 {
		d.mu.Unlock()
		_ = stream.Reset()
		return
	}
	d.serverSyncServed[remote] = now.Add(5 * time.Second)
	records := make([]signedServerRecord, 0, len(d.serverSignatures))
	for id, signature := range d.serverSignatures {
		if ad, ok := d.servers[id]; ok && validAdvertisement(ad, now) {
			records = append(records, signedServerRecord{ad, signature})
		}
	}
	d.mu.Unlock()
	writer := bufio.NewWriterSize(stream, 16*1024)
	enc := json.NewEncoder(writer)
	for _, record := range records {
		if err := enc.Encode(record); err != nil {
			_ = stream.Reset()
			return
		}
	}
	if err := writer.Flush(); err != nil {
		_ = stream.Reset()
	}
}

func (d *daemon) pullServerSnapshot(id peer.ID) error {
	ctx, cancel := context.WithTimeout(network.WithNoDial(d.ctx, "server snapshot on existing connection"), 4*time.Second)
	defer cancel()
	stream, err := d.host.NewStream(ctx, id, serverSyncProtocol)
	if err != nil {
		return err
	}
	defer stream.Close()
	_ = stream.SetReadDeadline(time.Now().Add(4 * time.Second))
	scanner := bufio.NewScanner(io.LimitReader(stream, int64(maxAdvertisements)*maxServerRecordSize))
	scanner.Buffer(make([]byte, 1024), maxServerRecordSize)
	for i := 0; i < maxAdvertisements && scanner.Scan(); i++ {
		var record signedServerRecord
		if json.Unmarshal(scanner.Bytes(), &record) == nil {
			d.receiveServer(record.Server, record.Signature, "")
		}
	}
	return scanner.Err()
}

func (d *daemon) serverSyncLoop() {
	// One pull per tick at most. A new or reconnected neighbor goes first;
	// periodic pulls reconcile missed updates without designating a master.
	next := make(map[peer.ID]time.Time)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case now := <-ticker.C:
			var chosen peer.ID
			var earliest time.Time
			neighbors := d.host.Network().Peers()
			for id := range next {
				if !slices.Contains(neighbors, id) {
					delete(next, id)
				}
			}
			for _, id := range neighbors {
				if due := next[id]; !now.Before(due) && (chosen == "" || due.Before(earliest)) {
					chosen, earliest = id, due
				}
			}
			if chosen != "" {
				delay := 45 * time.Second
				if err := d.pullServerSnapshot(chosen); err != nil {
					delay = 5 * time.Second
				}
				next[chosen] = time.Now().Add(delay)
			}
		}
	}
}

func (d *daemon) retryBootstrap(info peer.AddrInfo) {
	if info.ID == d.host.ID() {
		return
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if d.ctx.Err() != nil {
			return
		}
		if len(d.host.Network().ConnsToPeer(info.ID)) == 0 {
			ctx, cancel := context.WithTimeout(d.ctx, 4*time.Second)
			_ = d.host.Connect(ctx, info)
			cancel()
		}
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *daemon) refreshServerLeases() {
	d.serverPublishMu.Lock()
	defer d.serverPublishMu.Unlock()
	now := time.Now()
	for key, lease := range d.local {
		if !now.Before(lease.refreshAt) {
			lease.refreshAt = now.Add(serverRefreshInterval(lease.request.TTLSeconds))
			d.local[key] = lease
			if err := d.publish(lease.request); err != nil {
				d.emit(output{Type: "error", Error: err.Error()})
			}
		}
	}
}

func serverRefreshInterval(ttl int64) time.Duration {
	return min(30*time.Second, time.Duration(ttl)*time.Second/3)
}

func (d *daemon) serverLeaseLoop() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
			d.expireServers(time.Now())
			d.refreshServerLeases()
		}
	}
}

func (d *daemon) expireServers(now time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for key, ad := range d.servers {
		if !validAdvertisement(ad, now) {
			delete(d.servers, key)
			delete(d.serverSignatures, key)
		}
	}
	for key, mark := range d.serverSeen {
		if !now.Before(mark.forgetAfter) {
			delete(d.serverSeen, key)
		}
	}
}
