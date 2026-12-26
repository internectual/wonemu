package main

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The subprocess runs main with an ephemeral state directory and loopback
// listener. No public peers or persistent identity are used by the test.
func TestGameIdentitySidecarProcess(t *testing.T) {
	if os.Getenv("WON_TEST_GAME_IDENTITY_PROCESS") != "1" {
		return
	}
	os.Args = []string{os.Args[0], "-state-dir", os.Getenv("WON_TEST_GAME_IDENTITY_STATE"), "-listen", "/ip4/127.0.0.1/tcp/0"}
	flag.CommandLine = flag.NewFlagSet(os.Args[0], flag.ExitOnError)
	main()
	os.Exit(0)
}

func TestGameIdentitySidecarIPC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	start := func() func(command) output {
		t.Helper()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestGameIdentitySidecarProcess$")
		cmd.Env = append(os.Environ(), "WON_TEST_GAME_IDENTITY_PROCESS=1", "WON_TEST_GAME_IDENTITY_STATE="+t.TempDir())
		cmd.Stderr = os.Stderr
		stdin, err := cmd.StdinPipe()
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
		t.Cleanup(func() {
			_ = stdin.Close()
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		dec, enc := json.NewDecoder(stdout), json.NewEncoder(stdin)
		var ready output
		if err := dec.Decode(&ready); err != nil || ready.Type != "ready" || ready.PeerID == "" {
			t.Fatalf("sidecar not ready: %+v, %v", ready, err)
		}
		return func(request command) output {
			t.Helper()
			request.RequestID = "local-game-identity-test"
			if err := enc.Encode(request); err != nil {
				t.Fatal(err)
			}
			for {
				var result output
				if err := dec.Decode(&result); err != nil {
					t.Fatal(err)
				}
				if result.RequestID == request.RequestID {
					if result.Type != request.Op+"_result" {
						t.Fatalf("unexpected response to %q: %+v", request.Op, result)
					}
					return result
				}
			}
		}
	}
	client, server := start(), start()
	c := client(command{Op: "mesh_identity_public"})
	s := server(command{Op: "mesh_identity_public"})
	nonce := func() string { return server(command{Op: "mesh_identity_nonce"}).Nonce }
	newTranscript := func(nonce, clientID string) string {
		return gameIdentityDomain + "\n" + s.PeerID + "\n" + nonce + "\n" + clientID
	}
	n := nonce()
	transcript := newTranscript(n, c.PeerID)
	if c.PeerID == s.PeerID || !validGameIdentityTranscript(transcript, c.PeerID) {
		t.Fatalf("invalid identities or nonce from real IPC: %+v %+v %q", c, s, n)
	}
	proof := client(command{Op: "mesh_identity_sign", Transcript: transcript})
	if proof.Error != "" || proof.PeerID != c.PeerID || proof.Signature == "" {
		t.Fatalf("signing failed: %+v", proof)
	}
	verify := command{Op: "mesh_identity_verify", Owner: c.PeerID, PublicKey: c.PublicKey,
		Transcript: transcript, Signature: proof.Signature}
	if got := server(verify); got.Error != "" || !got.Verified {
		t.Fatalf("valid proof refused: %+v", got)
	}
	n2 := nonce()
	if n2 == n || !validGameIdentityTranscript(newTranscript(n2, c.PeerID), c.PeerID) {
		t.Fatal("expected a distinct valid second nonce")
	}
	verify.Transcript = newTranscript(n2, c.PeerID)
	if got := server(verify); got.Error != "" || got.Verified {
		t.Fatalf("wrong challenge not rejected: %+v", got)
	}
	if got := client(command{Op: "mesh_identity_sign", Transcript: newTranscript(n, s.PeerID)}); got.Error == "" || got.Signature != "" {
		t.Fatalf("signer accepted a different claimant: %+v", got)
	}
}
