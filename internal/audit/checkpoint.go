package audit

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"kigumi.sadman.xyz/kigumi/spec/audit"
)

// checkpointType is the event that signs the chain up to it.
const checkpointType = "core.audit.checkpoint"

// keyFile and keysDir are where Open keeps the key it makes, and the public
// keys of every key the log was signed with, for Verify.
const (
	keyFile = "checkpoint.key"
	keysDir = "keys"
)

// checkpoint is the event signing the chain as it stands: the seq and hash
// of the event before it. Being in the chain itself, it is covered by the
// next one.
func (l *Log) checkpoint(reason string) *audit.Event {
	sig := ed25519.Sign(l.key, CheckpointMessage(Emitter, l.o.Instance, l.seq, l.prev))
	now := l.now()
	return &audit.Event{
		SchemaVersion: audit.SchemaVersion, ID: newULID(now), Time: now.UTC(),
		Type: checkpointType, Class: "api_activity", Outcome: "success", Severity: "info",
		Actor: audit.Actor{Type: "system", Sub: "core"},
		Data: map[string]any{
			"reason": reason, "seq": int64(l.seq), "hash": l.prev,
			"keyId": l.kid, "signature": base64.StdEncoding.EncodeToString(sig),
		},
	}
}

// CheckpointMessage is what a checkpoint signs: the emitter, its instance,
// and the seq and hash of the last event it covers.
func CheckpointMessage(emitter, instance string, seq uint64, hash string) []byte {
	return []byte("kigumi-audit-checkpoint/v1\n" + emitter + "\n" + instance + "\n" + strconv.FormatUint(seq, 10) + "\n" + hash)
}

// KeyID names a public key: the first 16 hex digits of the SHA-256 of its
// DER form.
func KeyID(pub ed25519.PublicKey) string {
	der, _ := x509.MarshalPKIXPublicKey(pub)
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:8])
}

// loadKey reads the signing key at path, or, with no path, the one Open
// keeps in dir, made the first time. Its public key is kept in
// dir/keys/<id>.pem, where Verify finds it.
func loadKey(path, dir string) (ed25519.PrivateKey, string, error) {
	if path == "" {
		path = filepath.Join(dir, keyFile)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			if err := makeKey(path); err != nil {
				return nil, "", err
			}
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "PRIVATE KEY" {
		return nil, "", fmt.Errorf("%s: not a PEM PRIVATE KEY", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", path, err)
	}
	key, ok := k.(ed25519.PrivateKey)
	if !ok {
		return nil, "", fmt.Errorf("%s: an Ed25519 key is needed, not %T", path, k)
	}
	pub := key.Public().(ed25519.PublicKey)
	id := KeyID(pub)
	if err := keepPublic(dir, id, pub); err != nil {
		return nil, "", err
	}
	return key, id, nil
}

func makeKey(path string) error {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func keepPublic(dir, id string, pub ed25519.PublicKey) error {
	path := filepath.Join(dir, keysDir, id+".pem")
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return err
	}
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o644)
}

// ReadPublicKey reads a PEM PUBLIC KEY file, as keys/<id>.pem.
func ReadPublicKey(path string) (ed25519.PublicKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "PUBLIC KEY" {
		return nil, fmt.Errorf("%s: not a PEM PUBLIC KEY", path)
	}
	k, err := x509.ParsePKIXPublicKey(b.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	pub, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, fmt.Errorf("%s: not an Ed25519 key", path)
	}
	return pub, nil
}
