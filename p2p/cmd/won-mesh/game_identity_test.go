package main

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"

	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestGameIdentityProof(t *testing.T) {
	generate := func() (crypto.PrivKey, string, string) {
		t.Helper()
		priv, pub, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		id, err := peer.IDFromPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		key, err := crypto.MarshalPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		return priv, id.String(), base64.RawStdEncoding.EncodeToString(key)
	}
	priv, client, key := generate()
	_, server, otherKey := generate()
	nonce := strings.Repeat("ab", 32)
	transcript := gameIdentityDomain + "\n" + server + "\n" + nonce + "\n" + client
	sig, err := priv.Sign([]byte(transcript))
	if err != nil {
		t.Fatal(err)
	}
	signature := base64.RawStdEncoding.EncodeToString(sig)
	if !verifyGameIdentityProof(client, key, transcript, signature) {
		t.Fatal("valid proof refused")
	}
	for _, test := range []struct{ name, client, key, transcript, sig string }{
		{"fresh challenge", client, key, strings.Replace(transcript, nonce, strings.Repeat("cd", 32), 1), signature},
		{"different server", client, key, strings.Replace(transcript, server, client, 1), signature},
		{"different claimant", server, key, transcript, signature},
		{"different key", client, otherKey, transcript, signature},
		{"bad signature", client, key, transcript, strings.Repeat("A", 86)},
		{"noncanonical nonce", client, key, strings.Replace(transcript, nonce, strings.ToUpper(nonce), 1), signature},
		{"extra field", client, key, transcript + "\nextra", signature},
		{"invalid public key", client, strings.Repeat("A", 129), transcript, signature},
		{"invalid peer", client, key, strings.Replace(transcript, server, "not-a-peer", 1), signature},
	} {
		t.Run(test.name, func(t *testing.T) {
			if verifyGameIdentityProof(test.client, test.key, test.transcript, test.sig) {
				t.Fatal("accepted invalid proof")
			}
		})
	}
}
