package audit

import (
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"strconv"
)

// CheckpointType is the event that signs its emitter's chain up to the
// event before it.
const CheckpointType = "core.audit.checkpoint"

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

// ParsePublicKey reads a PEM PUBLIC KEY holding an Ed25519 key, as the
// keys a checkpoint names are kept and sent to sinks.
func ParsePublicKey(data []byte) (ed25519.PublicKey, error) {
	b, _ := pem.Decode(data)
	if b == nil || b.Type != "PUBLIC KEY" {
		return nil, errors.New("not a PEM PUBLIC KEY")
	}
	k, err := x509.ParsePKIXPublicKey(b.Bytes)
	if err != nil {
		return nil, err
	}
	pub, ok := k.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("not an Ed25519 key")
	}
	return pub, nil
}

// Checkpoint is what a checkpoint event's data says it signs.
type Checkpoint struct {
	// Seq and Hash are those of the last event it covers, the one before
	// it in the chain.
	Seq  uint64
	Hash string
	// KeyID names the key that signed it; Reason is why it was written:
	// start, stop, interval or count.
	KeyID, Reason string
	signature     []byte
}

// ReadCheckpoint reads the checkpoint e is, failing when e is not one or
// its data is malformed.
func ReadCheckpoint(e *Event) (Checkpoint, error) {
	if e.Type != CheckpointType {
		return Checkpoint{}, fmt.Errorf("event %s is a %s, not a checkpoint", e.ID, e.Type)
	}
	c := Checkpoint{}
	seq, ok := e.Data["seq"].(float64)
	if !ok {
		// An event built in Go, not read from JSON, holds an int64.
		if n, isInt := e.Data["seq"].(int64); isInt {
			seq, ok = float64(n), true
		}
	}
	c.Hash, _ = e.Data["hash"].(string)
	c.KeyID, _ = e.Data["keyId"].(string)
	c.Reason, _ = e.Data["reason"].(string)
	sig, _ := e.Data["signature"].(string)
	var err error
	c.signature, err = base64.StdEncoding.DecodeString(sig)
	if !ok || seq < 0 || c.KeyID == "" || sig == "" || err != nil {
		return Checkpoint{}, fmt.Errorf("checkpoint %s: its data is not a seq, hash, keyId and signature", e.ID)
	}
	c.Seq = uint64(seq)
	return c, nil
}

// Verify checks the signature of checkpoint c of emitter e with pub.
func (c Checkpoint) Verify(e *Event, pub ed25519.PublicKey) bool {
	return ed25519.Verify(pub, CheckpointMessage(e.Emitter.Name, e.Emitter.Instance, c.Seq, c.Hash), c.signature)
}
