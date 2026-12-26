package main

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/libp2p/go-libp2p/core/crypto"
	cryptopb "github.com/libp2p/go-libp2p/core/crypto/pb"
	"github.com/libp2p/go-libp2p/core/peer"
	"golang.org/x/crypto/scrypt"
	"golang.org/x/sys/unix"
)

const (
	meshKeyFile     = "mesh-identity.key"
	backupMagic     = "WONMESH-IDENTITY\x01"
	backupSaltSize  = 16
	backupNonceSize = 12
	maxIdentityFile = 1024
)

func readIdentityFile(path string, private bool) ([]byte, error) {
	// Reject symlinks, special files and overlarge input; do not follow a
	// replacement at the final component or wait on a FIFO.
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("identity file must be a regular file, not a symlink")
	}
	file, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	checked, err := file.Stat()
	if err != nil || !os.SameFile(info, checked) || !checked.Mode().IsRegular() ||
		checked.Size() <= 0 || checked.Size() > maxIdentityFile {
		return nil, errors.New("invalid identity file")
	}
	if private {
		stat, ok := checked.Sys().(*syscall.Stat_t)
		if !ok || int(stat.Uid) != os.Getuid() || checked.Mode().Perm()&0077 != 0 {
			return nil, errors.New("mesh key must belong to this user and be owner-only (mode 0600)")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxIdentityFile+1))
	if err != nil || len(raw) > maxIdentityFile {
		return nil, errors.New("could not read a bounded identity file")
	}
	return raw, nil
}

func decodeMeshKey(data []byte) (crypto.PrivKey, error) {
	key, err := crypto.UnmarshalPrivateKey(data)
	invalid := errors.New("invalid Ed25519 mesh identity key")
	if err != nil || key.Type() != cryptopb.KeyType_Ed25519 {
		return nil, invalid
	}
	raw, err := key.Raw()
	if err != nil {
		return nil, invalid
	}
	defer clear(raw)
	encoded, err := crypto.MarshalPrivateKey(key)
	if err != nil {
		return nil, invalid
	}
	defer clear(encoded)
	if len(raw) != ed25519.PrivateKeySize || !bytes.Equal(data, encoded) {
		return nil, invalid
	}
	derived := ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize])
	defer clear(derived)
	if !bytes.Equal(raw, derived) {
		return nil, invalid
	}
	return key, nil
}

func loadMeshIdentity(dir string) (crypto.PrivKey, error) {
	data, err := readIdentityFile(filepath.Join(dir, meshKeyFile), true)
	if err != nil {
		return nil, err
	}
	defer clear(data)
	return decodeMeshKey(data)
}

// Publish only a complete, fsynced file. Linking within the selected
// directory makes exclusive creation atomic even if another process wins
// the race. Existing keys and backup files are never replaced.
func writePrivateIdentityFile(path string, data []byte) error {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer root.Close()
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	temp := fmt.Sprintf(".wonmesh-identity-%x.tmp", suffix)
	file, err := root.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	defer file.Close()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := root.Link(temp, filepath.Base(path)); errors.Is(err, os.ErrExist) {
		return errors.New("a file already exists at this destination; nothing was overwritten")
	} else if err != nil {
		return err
	}
	if err := root.Remove(temp); err != nil {
		return err
	}
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func identitySlotVacant(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, meshKeyFile)); err == nil {
		return errors.New("this state directory already has a mesh identity; choose a fresh directory")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func installMeshIdentity(dir string, key crypto.PrivKey) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() || info.Mode().Perm()&0022 != 0 {
		return errors.New("choose a state directory owned by you and not writable by other users")
	}
	if err := identitySlotVacant(dir); err != nil {
		return err
	}
	encoded, err := crypto.MarshalPrivateKey(key)
	if err != nil {
		return err
	}
	defer clear(encoded)
	return writePrivateIdentityFile(filepath.Join(dir, meshKeyFile), encoded)
}

func createMeshIdentity(dir string) (crypto.PrivKey, error) {
	key, _, err := crypto.GenerateEd25519Key(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := installMeshIdentity(dir, key); err != nil {
		return nil, err
	}
	return key, nil
}

func loadOrCreateIdentity(dir string) (crypto.PrivKey, error) {
	key, err := loadMeshIdentity(dir)
	if errors.Is(err, os.ErrNotExist) {
		return createMeshIdentity(dir)
	}
	return key, err
}

func backupCipher(passphrase, salt []byte) (cipher.AEAD, error) {
	// These parameters are fixed by the v1 format. Never read KDF cost
	// settings from a backup supplied by someone else.
	secret, err := scrypt.Key(passphrase, salt, 1<<17, 8, 1, 32)
	if err != nil {
		return nil, err
	}
	defer clear(secret)
	block, err := aes.NewCipher(secret)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func validBackupPassphrase(password []byte) bool {
	return len(password) <= 1024 && utf8.Valid(password) && utf8.RuneCount(password) >= 12 &&
		!bytes.ContainsAny(password, "\x00\r\n") && strings.TrimSpace(string(password)) != ""
}

func encryptMeshBackup(key crypto.PrivKey, passphrase []byte) ([]byte, error) {
	if !validBackupPassphrase(passphrase) {
		return nil, errors.New("use a passphrase of at least 12 characters")
	}
	header := make([]byte, len(backupMagic)+backupSaltSize+backupNonceSize)
	copy(header, backupMagic)
	salt := header[len(backupMagic) : len(backupMagic)+backupSaltSize]
	nonce := header[len(backupMagic)+backupSaltSize:]
	if _, err := rand.Read(header[len(backupMagic):]); err != nil {
		return nil, err
	}
	gcm, err := backupCipher(passphrase, salt)
	if err != nil {
		return nil, err
	}
	cleartext, err := crypto.MarshalPrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(cleartext)
	return append(header, gcm.Seal(nil, nonce, cleartext, header)...), nil
}

func decryptMeshBackup(backup, passphrase []byte) (crypto.PrivKey, error) {
	at := len(backupMagic) + backupSaltSize + backupNonceSize
	if len(backup) <= at+16 || len(backup) > maxIdentityFile || !bytes.HasPrefix(backup, []byte(backupMagic)) {
		return nil, errors.New("not a supported won-mesh identity backup")
	}
	if !validBackupPassphrase(passphrase) {
		return nil, errors.New("invalid backup passphrase")
	}
	salt := backup[len(backupMagic) : len(backupMagic)+backupSaltSize]
	nonce := backup[len(backupMagic)+backupSaltSize : at]
	gcm, err := backupCipher(passphrase, salt)
	if err != nil {
		return nil, err
	}
	cleartext, err := gcm.Open(nil, nonce, backup[at:], backup[:at])
	if err != nil {
		return nil, errors.New("backup passphrase is incorrect or the backup was altered")
	}
	defer clear(cleartext)
	return decodeMeshKey(cleartext)
}

func readBackupPassphrase(input io.Reader, confirm bool) ([]byte, error) {
	reader := bufio.NewReaderSize(input, 2048)
	line := func() ([]byte, error) {
		data, err := reader.ReadSlice('\n')
		if err != nil {
			return nil, errors.New("expected a passphrase line on standard input")
		}
		return bytes.Clone(bytes.TrimSuffix(data, []byte("\n"))), nil
	}
	first, err := line()
	if err != nil {
		return nil, err
	}
	if confirm {
		second, err := line()
		same := err == nil && bytes.Equal(first, second)
		clear(second)
		if !same {
			clear(first)
			return nil, errors.New("backup passphrases do not match")
		}
	}
	return first, nil
}

func runIdentityCommand(args []string, input io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("use: won-mesh identity create|show|backup|restore --state-dir DIRECTORY [--file BACKUP --passphrase-stdin]")
	}
	op := args[0]
	if op != "create" && op != "show" && op != "backup" && op != "restore" {
		return errors.New("unknown identity action (use create, show, backup, or restore)")
	}
	flags := flag.NewFlagSet("identity "+op, flag.ContinueOnError)
	dir := flags.String("state-dir", "", "exact directory containing mesh-identity.key")
	file := flags.String("file", "", "encrypted backup file path")
	fromPipe := flags.Bool("passphrase-stdin", false, "read passphrase from a private input pipe (twice for backup)")
	if err := flags.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if *dir == "" || flags.NArg() != 0 {
		return errors.New("--state-dir is required")
	}
	var key crypto.PrivKey
	var err error
	switch op {
	case "create":
		key, err = createMeshIdentity(*dir)
	case "show":
		key, err = loadMeshIdentity(*dir)
	case "backup", "restore":
		if *file == "" || !*fromPipe {
			return errors.New("backup and restore require --file and --passphrase-stdin; do not put the passphrase on the command line")
		}
		if f, ok := input.(*os.File); ok {
			info, statErr := f.Stat()
			if statErr != nil || info.Mode()&os.ModeCharDevice != 0 {
				return errors.New("pipe the passphrase from a hidden prompt, not a terminal with echo")
			}
		}
		if op == "restore" {
			if err := identitySlotVacant(*dir); err != nil {
				return err
			}
		}
		passphrase, readErr := readBackupPassphrase(input, op == "backup")
		if readErr != nil {
			return readErr
		}
		defer clear(passphrase)
		key, err = archiveMeshIdentity(op, *dir, *file, passphrase)

	}
	if err != nil {
		return err
	}
	id, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]string{"action": op, "peer_id": id.String()})
}

func archiveMeshIdentity(op, dir, path string, passphrase []byte) (crypto.PrivKey, error) {
	if op == "backup" {
		key, err := loadMeshIdentity(dir)
		if err != nil {
			return nil, err
		}
		backup, err := encryptMeshBackup(key, passphrase)
		if err != nil {
			return nil, err
		}
		return key, writePrivateIdentityFile(path, backup)
	}
	backup, err := readIdentityFile(path, false)
	if err != nil {
		return nil, err
	}
	key, err := decryptMeshBackup(backup, passphrase)
	if err != nil {
		return nil, err
	}
	return key, installMeshIdentity(dir, key)
}
