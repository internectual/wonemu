package main

import (
	"encoding/base64"
	"strings"

	"github.com/libp2p/go-libp2p/core/crypto"
	cryptopb "github.com/libp2p/go-libp2p/core/crypto/pb"
	"github.com/libp2p/go-libp2p/core/peer"
)

const gameIdentityDomain = "wonemu-game-connection-v1"

// validGameIdentityTranscript requires the canonical transcript and binds it to
// the signing/verified client. The game server owns nonce expiry and consumption.
func validGameIdentityTranscript(transcript, client string) bool {
	const peerLimit = 128
	if len(transcript) > len(gameIdentityDomain)+3+2*peerLimit+64 || len(client) > peerLimit {
		return false
	}
	parts := strings.Split(transcript, "\n")
	if len(parts) != 4 || parts[0] != gameIdentityDomain || len(parts[2]) != 64 || parts[3] != client {
		return false
	}
	for _, b := range parts[2] {
		if !(b >= '0' && b <= '9' || b >= 'a' && b <= 'f') {
			return false
		}
	}
	for _, claimed := range []string{parts[1], parts[3]} {
		if len(claimed) == 0 || len(claimed) > peerLimit {
			return false
		}
		id, err := peer.Decode(claimed)
		if err != nil || id.String() != claimed {
			return false
		}
	}
	return true
}

func verifyGameIdentityProof(client, publicKey, transcript, signature string) bool {
	if !validGameIdentityTranscript(transcript, client) || len(publicKey) > 128 || len(signature) != 86 {
		return false
	}
	raw := base64.RawStdEncoding.Strict()
	keyBytes, keyErr := raw.DecodeString(publicKey)
	sig, sigErr := raw.DecodeString(signature)
	if keyErr != nil || sigErr != nil || len(sig) != 64 {
		return false
	}
	key, err := crypto.UnmarshalPublicKey(keyBytes)
	if err != nil || key.Type() != cryptopb.KeyType_Ed25519 {
		return false
	}
	canonical, err := crypto.MarshalPublicKey(key)
	if err != nil || raw.EncodeToString(canonical) != publicKey || raw.EncodeToString(sig) != signature {
		return false
	}
	id, err := peer.IDFromPublicKey(key)
	if err != nil || id.String() != client {
		return false
	}
	verified, err := key.Verify([]byte(transcript), sig)
	return err == nil && verified
}
