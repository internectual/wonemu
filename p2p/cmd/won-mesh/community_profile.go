package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/libp2p/go-libp2p/core/crypto/pb"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
)

const profileProtocol = protocol.ID("/wonemu/community-profile/1.0.0")
const profileFile = "mesh-public-profile.json"
const maxProfileBytes = 1024
const profileTimeout = 2 * time.Second

type publicProfile struct {
	PeerID      string `json:"peer_id"`
	DisplayName string `json:"display_name"`
	Bio         string `json:"bio,omitempty"`
}

func validProfilePeer(value string) (peer.ID, bool) {
	if len(value) > 64 {
		return "", false
	}
	id, err := peer.Decode(value)
	if err != nil || id.String() != value {
		return "", false
	}
	key, err := id.ExtractPublicKey()
	return id, err == nil && key.Type() == pb.KeyType_Ed25519
}

func profileText(s string, max int) bool {
	if len(s) > max || strings.TrimSpace(s) != s {
		return false
	}
	for _, c := range s {
		// Retail profile text is not Unicode-safe and supports markup.
		if c < ' ' || c > '~' || c == '<' || c == '>' || c == '\\' {
			return false
		}
	}
	return true
}

func decodePublicProfile(input io.Reader, expected string) *publicProfile {
	raw, err := io.ReadAll(io.LimitReader(input, maxProfileBytes+1))
	if err != nil || len(raw) > maxProfileBytes {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var card publicProfile
	if decoder.Decode(&card) != nil || card.PeerID != expected ||
		len(card.DisplayName) == 0 || !profileText(card.DisplayName, 32) ||
		!profileText(card.Bio, 160) {
		return nil
	}
	var extra json.RawMessage
	if decoder.Decode(&extra) != io.EOF {
		return nil
	}
	return &card
}

func (d *daemon) localPublicProfile() *publicProfile {
	// Read the explicit owner-only file on demand. Never inspect the community
	// DB, cache a published card, or publish one for a different key.
	data, err := readIdentityFile(filepath.Join(d.profileState, profileFile), true)
	if err != nil {
		return nil
	}
	return decodePublicProfile(bytes.NewReader(data), d.owner)
}

func (d *daemon) servePublicProfile(s network.Stream) {
	select {
	case d.profileServe <- struct{}{}:
		defer func() { <-d.profileServe }()
	default:
		_ = s.Reset()
		return
	}
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(profileTimeout))
	if card := d.localPublicProfile(); card != nil {
		_ = json.NewEncoder(s).Encode(card)
	}
}

func (d *daemon) fetchPublicProfile(target string) (*publicProfile, error) {
	id, ok := validProfilePeer(target)
	if !ok {
		return nil, errors.New("invalid or disabled profile lookup")
	}
	if target == d.owner {
		if !d.profileEnabled {
			return nil, nil
		}
		return d.localPublicProfile(), nil
	}
	// The libp2p encrypted stream binds the exchange to the requested Ed25519
	// peer. Only ask an already-connected owner; no gossip, discovery, relay
	// cache or forwarding by other community peers.
	ctx, cancel := context.WithTimeout(d.ctx, profileTimeout)
	defer cancel()
	s, err := d.host.NewStream(network.WithNoDial(ctx, "online community profile"), id, profileProtocol)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	_ = s.SetDeadline(time.Now().Add(profileTimeout))
	return decodePublicProfile(s, target), nil
}

func (d *daemon) requestPublicProfile(cmd command) {
	result := output{Type: "mesh_public_profile_result", RequestID: cmd.RequestID, PeerID: cmd.Owner}
	select {
	case d.profileFetch <- struct{}{}:
		go func() {
			defer func() { <-d.profileFetch }()
			result.Profile, _ = d.fetchPublicProfile(cmd.Owner)
			d.emit(result)
		}()
	default:
		d.emit(result)
	}
}
