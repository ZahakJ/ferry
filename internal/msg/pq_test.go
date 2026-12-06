package msg

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/mlkem"
	"crypto/mlkem/mlkemtest"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/ZahakJ/ferry/internal/keys"
)

func newID(t *testing.T, name string) *keys.Identity {
	t.Helper()
	id, err := keys.New(name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// oldID is an identity as an older ferry has it: no ML-KEM key.
func oldID(t *testing.T, name string) *keys.Identity {
	id := newID(t, name)
	id.KEMSeed = nil
	return id
}

func note(t *testing.T, to keys.Public, text string) *Message {
	m, err := New(to, Note, text, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestV2RoundTrip(t *testing.T) {
	a, b := newID(t, "a"), newID(t, "b")
	env, err := Seal(a, b.Public(), note(t, b.Public(), "hi"))
	if err != nil {
		t.Fatal(err)
	}
	if env[0] != v2 {
		t.Fatal("not a version 2 envelope")
	}
	// b already pinned a: nothing to learn.
	o, err := Open(b, keys.Contacts{"a": {Name: "a", Key: a.Public(), PQSince: time.Now()}}, env)
	if err != nil || !o.PQ || o.Learn != nil || o.Msg.Text != "hi" {
		t.Fatal(o, err)
	}
	// b knew a only classically: it learns a's signed ML-KEM key.
	o, err = Open(b, keys.Contacts{"a": {Name: "a", Key: a.Public().Classical()}}, env)
	if err != nil || o.Learn == nil || !bytes.Equal(o.Learn.KEM, a.Public().KEM) || o.Learn.VerifyKEM() != nil {
		t.Fatal(o, err)
	}
}

// An envelope from an older ferry opens, reported classical.
func TestOldSenderNewRecipient(t *testing.T) {
	allowClassical(t)
	a, b := oldID(t, "a"), newID(t, "b")
	env, err := oldSeal(a, b.Public(), note(t, b.Public(), "from the past"))
	if err != nil {
		t.Fatal(err)
	}
	o, err := Open(b, keys.Contacts{"a": {Name: "a", Key: a.Public()}}, env)
	if err != nil || o.PQ || o.Learn != nil || o.Msg.Text != "from the past" {
		t.Fatal(o, err)
	}
}

// To a contact whose ML-KEM key is unknown, ferry seals version 1, which
// an older ferry opens, and announces its own ML-KEM key alongside.
func TestNewSenderOldRecipient(t *testing.T) {
	allowClassical(t)
	a, b := newID(t, "a"), oldID(t, "b")
	env, err := Seal(a, b.Public(), note(t, b.Public(), "to the past"))
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := oldOpen(b, keys.Contacts{"a": {Name: "a", Key: a.Public()}}, env)
	if err != nil || m.Text != "to the past" {
		t.Fatal(m, err)
	}
	var e envelope
	json.Unmarshal(env, &e)
	if e.Q == nil || !bytes.Equal(e.Q.KEM, a.Public().KEM) {
		t.Fatal("no announcement")
	}
}

// A current recipient learns the sender's key from a version 1
// announcement; a forged announcement is ignored.
func TestV1AnnouncementLearned(t *testing.T) {
	allowClassical(t)
	a, b := newID(t, "a"), newID(t, "b")
	cs := keys.Contacts{"a": {Name: "a", Key: a.Public().Classical()}}
	env, _ := Seal(a, b.Public().Classical(), note(t, b.Public(), "x"))
	o, err := Open(b, cs, env)
	if err != nil || o.PQ || o.Learn == nil || !bytes.Equal(o.Learn.KEM, a.Public().KEM) {
		t.Fatal(o, err)
	}
	var e envelope
	json.Unmarshal(env, &e)
	e.Q.Sig[0] ^= 1
	forged, _ := json.Marshal(e)
	o, err = Open(b, cs, forged)
	if err != nil || o.Learn != nil {
		t.Fatal("forged announcement learned", err)
	}
	// Another identity's genuine key, attached to a's envelope, is
	// rejected too: the signature binds the key to its own identity.
	c := newID(t, "c")
	e.Q = &announce{KEM: c.Public().KEM, Sig: c.Public().KEMSig}
	forged, _ = json.Marshal(e)
	if o, err := Open(b, cs, forged); err != nil || o.Learn != nil {
		t.Fatal("someone else's key learned", err)
	}
}

// Once a contact is pinned, a classical envelope it wrote after the pin
// is refused; one from before is still read; and one announcing the
// pinned key (a current ferry that has not learned ours yet) is read.
func TestMailboxDowngradeRefused(t *testing.T) {
	allowClassical(t)
	a, b := newID(t, "a"), newID(t, "b")
	pin := time.Now().Add(-time.Hour)
	cs := keys.Contacts{"a": {Name: "a", Key: a.Public(), PQSince: pin}}

	env, _ := oldSeal(a, b.Public(), note(t, b.Public(), "stripped"))
	o, err := Open(b, cs, env)
	if !errors.Is(err, ErrDowngrade) {
		t.Fatalf("classical envelope after the pin: %v", err)
	}
	// Refused, but authentic: handed back to be kept aside, not destroyed.
	if o == nil || o.Msg.Text != "stripped" || o.From.Name != "a" {
		t.Fatal("refused envelope not returned for keeping")
	}

	before := note(t, b.Public(), "queued before the upgrade")
	before.TS = pin.Add(-time.Minute).UnixMilli()
	env, _ = oldSeal(a, b.Public(), before)
	if _, err := Open(b, cs, env); err != nil {
		t.Fatalf("envelope from before the pin: %v", err)
	}

	env, _ = Seal(a, b.Public().Classical(), note(t, b.Public(), "no key for you yet"))
	if o, err := Open(b, cs, env); err != nil || o.PQ {
		t.Fatalf("announcing envelope: %v", err)
	}

	// A sender that knows the recipient's key never seals classically.
	env, _ = Seal(a, b.Public(), note(t, b.Public(), "y"))
	if env[0] != v2 {
		t.Fatal("sealed classically to a pinned contact")
	}
}

func TestV2KEMChanged(t *testing.T) {
	a, b, c := newID(t, "a"), newID(t, "b"), newID(t, "c")
	k := a.Public()
	k.KEM, k.KEMSig = c.Public().KEM, c.Public().KEMSig // pinned some other key
	env, _ := Seal(a, b.Public(), note(t, b.Public(), "x"))
	if _, err := Open(b, keys.Contacts{"a": {Name: "a", Key: k, PQSince: time.Now()}}, env); !errors.Is(err, keys.ErrKEMChanged) {
		t.Fatal(err)
	}
}

// Every byte region of a version 2 envelope is authenticated.
func TestV2TamperEveryField(t *testing.T) {
	a, b := newID(t, "a"), newID(t, "b")
	env, _ := Seal(a, b.Public(), note(t, b.Public(), "tamper with me"))
	cs := keys.Contacts{"a": {Name: "a", Key: a.Public()}}
	if _, err := Open(b, cs, env); err != nil {
		t.Fatal(err)
	}
	regions := []struct {
		name     string
		from, to int
	}{
		{"version", 0, 1},
		{"sender id", 1, offEph},
		{"ephemeral x25519", offEph, offCT},
		{"ml-kem ciphertext", offCT, offOwnKEM},
		{"sender ml-kem key", offOwnKEM, offOwnSig},
		{"sender ml-kem signature", offOwnSig, offNonce},
		{"nonce", offNonce, headerSize},
		{"ciphertext", headerSize, len(env) - 16},
		{"tag", len(env) - 16, len(env)},
	}
	for _, r := range regions {
		for _, i := range []int{r.from, (r.from + r.to) / 2, r.to - 1} {
			bad := bytes.Clone(env)
			bad[i] ^= 0x01
			if _, err := Open(b, cs, bad); err == nil {
				t.Errorf("%s: byte %d flipped, envelope still opened", r.name, i)
			}
		}
	}
	for _, n := range []int{0, 1, headerSize, len(env) - 1} {
		if _, err := Open(b, cs, env[:n]); err == nil {
			t.Errorf("truncated to %d bytes, still opened", n)
		}
	}
	// Not for us: a third party cannot open it.
	c := newID(t, "c")
	if _, err := Open(c, cs, env); err == nil {
		t.Error("opened by a third party")
	}
}

// Version 1 fields are authenticated as before.
func TestV1TamperEveryField(t *testing.T) {
	allowClassical(t)
	a, b := newID(t, "a"), newID(t, "b")
	cs := keys.Contacts{"a": {Name: "a", Key: a.Public()}}
	env, _ := Seal(a, b.Public().Classical(), note(t, b.Public(), "x"))
	for _, change := range []func(*envelope){
		func(e *envelope) { e.V = 2 },
		func(e *envelope) { e.From = b.Public().ID() },
		func(e *envelope) { e.Nonce[0] ^= 1 },
		func(e *envelope) { e.CT[0] ^= 1 },
		func(e *envelope) { e.CT[len(e.CT)-1] ^= 1 },
	} {
		var e envelope
		json.Unmarshal(env, &e)
		change(&e)
		bad, _ := json.Marshal(e)
		if _, err := Open(b, cs, bad); err == nil {
			t.Error("tampered version 1 envelope opened")
		}
	}
}

// ---- fixed vector ----

func det(label string, n int) []byte {
	h := sha512.Sum512([]byte("ferry test vector " + label))
	return h[:n]
}

func detID(name string) *keys.Identity {
	return &keys.Identity{
		Name:    name,
		SignKey: ed25519.NewKeyFromSeed(det(name+" sign", 32)),
		BoxKey:  det(name+" box", 32),
		KEMSeed: det(name+" kem", 64),
	}
}

// A version 2 envelope built from fixed inputs must not change, so any
// change to the format or the key schedule is deliberate. All inputs are
// derived from labels at run time.
func TestV2Vector(t *testing.T) {
	a, b := detID("alice"), detID("bob")
	m := &Message{V: 1, ID: "00112233445566778899aabb", To: b.Public().ID(), TS: 1767225600000, Type: Note, Text: "fixed"}
	m.Sign(a)
	plain, _ := json.Marshal(m)
	eph, err := ecdh.X25519().NewPrivateKey(det("ephemeral", 32))
	if err != nil {
		t.Fatal(err)
	}
	env, err := sealV2(a, b.Public(), plain, eph, func(ek *mlkem.EncapsulationKey768) ([]byte, []byte, error) {
		return mlkemtest.Encapsulate768(ek, det("encapsulation", 32))
	}, det("nonce", 24))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(env)
	const want = "b07ef4eb70bf82154aa1d0879a6809cf77f74b6a573463d839d95975692cd37e"
	if got := hex.EncodeToString(sum[:]); got != want {
		t.Fatalf("version 2 envelope changed: sha256 %s, %d bytes", got, len(env))
	}
	o, err := Open(b, keys.Contacts{"alice": {Name: "alice", Key: a.Public()}}, env)
	if err != nil || o.Msg.Text != "fixed" {
		t.Fatal(err)
	}
}
