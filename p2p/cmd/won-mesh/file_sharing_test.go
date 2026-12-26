package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
)

func TestVerifiedShareSnapshotIsIndependentOfSource(t *testing.T) {
	path := filepath.Join(t.TempDir(), "level.ter")
	original := "original terrain bytes"
	altered := "modified terrain bytes"
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(original))
	hash := hex.EncodeToString(sum[:])
	share := sharedFile{manifest: fileManifest{Size: int64(len(original))}, path: path}
	snapshot, err := verifiedShareSnapshot(share, hash)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	if _, err := os.Stat(snapshot.Name()); !os.IsNotExist(err) {
		t.Fatal("temporary sending copy is visible on disk", err)
	}
	if err := os.WriteFile(path, []byte(altered), 0600); err != nil {
		t.Fatal(err)
	}
	if data, err := io.ReadAll(snapshot); err != nil || string(data) != original {
		t.Fatalf("snapshot was not the verified original: %q %v", data, err)
	}
	if again, err := verifiedShareSnapshot(share, hash); err == nil {
		again.Close()
		t.Fatal("same-size source mutation was accepted with old hash")
	}
}

func TestFileDownloadLimitNegotiation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	server := gameTestHost(t, "/ip4/127.0.0.1/tcp/0")
	client := gameTestHost(t, "")
	if err := client.Connect(ctx, peer.AddrInfo{ID: server.ID(), Addrs: server.Addrs()}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "synthetic.rec")
	data := bytes.Repeat([]byte{1, 2, 3, 4}, (64*1024)/4)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	hash := hex.EncodeToString(sum[:])
	owner := server.ID().String()
	now := time.Now().Unix()
	manifest := fileManifest{Version: 1, Owner: owner, Name: filepath.Base(path),
		Extension: ".rec", SHA256: hash, Size: int64(len(data)), Sequence: 1,
		IssuedAt: now, ExpiresAt: now + 60}
	sender := &daemon{ctx: ctx, host: server,
		shared:        map[string]sharedFile{hash: {manifest: manifest, path: path}},
		transferSlots: make(chan struct{}, 4)}
	receiver := &daemon{ctx: ctx, host: client, files: map[string]fileManifest{owner + "/" + hash: manifest}}
	server.SetStreamHandler(fileProtocol, sender.handleFileStream)
	// An old sender advertises only the unlimited protocol. Limited mode
	// must not negotiate that protocol or create a destination file.
	limitedDir := t.TempDir()
	if _, err := receiver.fetchFile(owner, hash, limitedDir, 64); err == nil ||
		!strings.Contains(err.Error(), "updated sidecar") {
		t.Fatalf("old sender did not refuse the cap: %v", err)
	}
	if entries, err := os.ReadDir(limitedDir); err != nil || len(entries) != 0 {
		t.Fatalf("refused limit left files: %v %v", entries, err)
	}
	ordinary, err := receiver.fetchFile(owner, hash, t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(ordinary); err != nil || !bytes.Equal(got, data) {
		t.Fatal("unlimited transfer no longer works with an old sender", err)
	}

	server.SetStreamHandler(limitedFileProtocol, func(s network.Stream) {
		defer s.Close()
		_, _ = bufio.NewReader(s).ReadString('\n')
		_ = json.NewEncoder(s).Encode(map[string]any{
			"ok": true, "size": len(data), "sha256": hash, "limit_kib": 128,
		})
	})
	if _, err := receiver.fetchFile(owner, hash, limitedDir, 64); err == nil ||
		!strings.Contains(err.Error(), "did not confirm") {
		t.Fatalf("mismatched limit was not refused: %v", err)
	}
	if entries, err := os.ReadDir(limitedDir); err != nil || len(entries) != 0 {
		t.Fatalf("mismatched limit left files: %v %v", entries, err)
	}

	server.SetStreamHandler(limitedFileProtocol, sender.handleFileStream)
	start := time.Now()
	limited, err := receiver.fetchFile(owner, hash, limitedDir, 64)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < time.Second {
		t.Fatalf("64 KiB at 64 KiB/s took only %v", elapsed)
	}
	if got, err := os.ReadFile(limited); err != nil || !bytes.Equal(got, data) {
		t.Fatal("limited transfer did not verify", err)
	}
}

func TestDownloadLimitValidationAndCancellation(t *testing.T) {
	for _, limit := range []int{-1, 1, 8193} {
		if err := validateDownloadLimit(limit, 4096); err == nil {
			t.Fatalf("accepted invalid limit %d", limit)
		}
	}
	if err := validateDownloadLimit(32, 64<<20); err == nil {
		t.Fatal("accepted a rate unlikely to finish the file before the deadline")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	var dst bytes.Buffer
	n, err := copySharedFile(ctx, &dst, bytes.NewReader(make([]byte, 4096)), 4096, 32)
	if !errors.Is(err, context.DeadlineExceeded) || n != 0 || dst.Len() != 0 {
		t.Fatalf("cancelled pacing wrote data: n=%d, err=%v", n, err)
	}
}
