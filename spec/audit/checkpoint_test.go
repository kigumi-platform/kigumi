package audit

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"testing"
)

// A checkpoint read back from its JSON verifies with the key that signed
// it, and with no other, and not once its data changed.
func TestCheckpoint(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(pub)
	parsed, err := ParsePublicKey(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
	if err != nil || !parsed.Equal(pub) {
		t.Fatalf("parse: %v", err)
	}
	sig := ed25519.Sign(key, CheckpointMessage("core", "kigumi-0", 41, "sha256:ab"))
	raw, _ := json.Marshal(Event{ID: "x", Type: CheckpointType, Emitter: Emitter{Name: "core", Instance: "kigumi-0", Seq: 42},
		Data: map[string]any{"seq": 41, "hash": "sha256:ab", "keyId": KeyID(pub), "reason": "interval", "signature": base64.StdEncoding.EncodeToString(sig)}})
	var e Event
	json.Unmarshal(raw, &e)
	c, err := ReadCheckpoint(&e)
	if err != nil || c.Seq != 41 || c.KeyID != KeyID(pub) || c.Reason != "interval" {
		t.Fatalf("%+v %v", c, err)
	}
	if !c.Verify(&e, pub) {
		t.Error("does not verify with its key")
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	if c.Verify(&e, other) {
		t.Error("verifies with another key")
	}
	c.Seq = 40
	if c.Verify(&e, pub) {
		t.Error("verifies for another seq")
	}
	if _, err := ReadCheckpoint(&Event{Type: "core.plugin.restart"}); err == nil {
		t.Error("read a checkpoint of another type")
	}
	if _, err := ReadCheckpoint(&Event{Type: CheckpointType, Data: map[string]any{"seq": 1.0}}); err == nil {
		t.Error("read a checkpoint without a signature")
	}
}
