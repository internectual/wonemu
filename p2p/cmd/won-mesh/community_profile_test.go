package main

import (
	"crypto/rand"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestPublicMeshProfileValidation(t *testing.T) {
	_, pub, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id, err := peer.IDFromPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := validProfilePeer(id.String()); !ok || got != id {
		t.Fatal("valid peer not recognized")
	}
	if _, ok := validProfilePeer("Pilot"); ok {
		t.Fatal("accepted a display name as an identity")
	}
	card := publicProfile{PeerID: id.String(), DisplayName: "Pilot", Bio: "Public fixture"}
	raw, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	s := string(raw)
	if got := decodePublicProfile(strings.NewReader(s), id.String()); got == nil || *got != card {
		t.Fatalf("wrong card: %+v", got)
	}
	for label, bad := range map[string]string{
		"overlong":    s + strings.Repeat(" ", maxProfileBytes),
		"trailing":    s + "{}",
		"extra field": strings.TrimSuffix(s, "}") + `,"email":"test@example.invalid"}`,
		"line break":  strings.Replace(s, "Public fixture", `Public\nfixture`, 1),
		"markup":      strings.Replace(s, "Pilot", "<Pilot>", 1),
		"escape":      strings.Replace(s, "Public fixture", `Public\\Sfixture`, 1),
		"wrong owner": strings.Replace(s, id.String(), "another-peer", 1),
	} {
		if got := decodePublicProfile(strings.NewReader(bad), id.String()); got != nil {
			t.Errorf("accepted %s", label)
		}
	}
	state := t.TempDir()
	file := filepath.Join(state, profileFile)
	source := filepath.Join(state, "fixture.json")
	d := &daemon{owner: id.String(), profileState: state}
	if err := os.WriteFile(source, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, file); err != nil {
		t.Fatal(err)
	}
	if d.localPublicProfile() != nil {
		t.Fatal("published a profile through a symlink")
	}
}
