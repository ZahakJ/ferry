package keys

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func home(t *testing.T) string {
	d := filepath.Join(t.TempDir(), "ferry")
	t.Setenv("FERRY_HOME", d)
	return d
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func TestNewIdentityStoresKEM(t *testing.T) {
	d := home(t)
	id, created, err := LoadOrCreate()
	if err != nil || !created || len(id.KEMSeed) != 64 {
		t.Fatal(err, created)
	}
	if m := mode(t, filepath.Join(d, "identity.json")); m != 0o600 {
		t.Fatalf("identity file mode %o", m)
	}
	if m := mode(t, d); m != 0o700 {
		t.Fatalf("state dir mode %o", m)
	}
	again, err := Load()
	if err != nil || !bytes.Equal(again.KEMSeed, id.KEMSeed) {
		t.Fatal("ML-KEM key not stored", err)
	}
	if p := id.Public(); !p.HasKEM() || p.VerifyKEM() != nil {
		t.Fatal("public identity lacks a signed ML-KEM key")
	}
}

// An identity from before post-quantum support gains a stored ML-KEM key,
// the same one each time, with the same permissions as the others.
func TestUpgradeOldIdentity(t *testing.T) {
	d := home(t)
	old, _ := New("old")
	old.KEMSeed = nil
	if err := Save(old); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d, "identity.json")
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "kem_seed") {
		t.Fatal("old identity has a kem_seed")
	}
	id, err := Load()
	if err != nil || len(id.KEMSeed) != 64 {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(path)
	if !strings.Contains(string(b), "kem_seed") {
		t.Fatal("upgraded key not stored")
	}
	if m := mode(t, path); m != 0o600 {
		t.Fatalf("identity file mode %o", m)
	}
	// Another process upgrading the same old file derives the same key.
	Save(old)
	id2, _ := Load()
	if !bytes.Equal(id.KEMSeed, id2.KEMSeed) {
		t.Fatal("upgrade is not deterministic")
	}
	if id.Public().ID() != old.Public().ID() {
		t.Fatal("upgrade changed the identity's ID")
	}
}

func TestVerifyKEM(t *testing.T) {
	a, _ := New("a")
	b, _ := New("b")
	p := a.Public()
	if p.VerifyKEM() != nil {
		t.Fatal("valid key rejected")
	}
	if p.Classical().VerifyKEM() != nil || p.Classical().HasKEM() {
		t.Fatal("classical identity mishandled")
	}
	for name, change := range map[string]func(*Public){
		"kem":      func(p *Public) { p.KEM = bytes.Clone(p.KEM); p.KEM[7] ^= 1 },
		"sig":      func(p *Public) { p.KEMSig = bytes.Clone(p.KEMSig); p.KEMSig[7] ^= 1 },
		"box":      func(p *Public) { p.Box = b.Public().Box },
		"sign":     func(p *Public) { p.Sign = b.Public().Sign },
		"other":    func(p *Public) { p.KEM, p.KEMSig = b.Public().KEM, b.Public().KEMSig },
		"short":    func(p *Public) { p.KEM = p.KEM[:100] },
		"nosig":    func(p *Public) { p.KEMSig = nil },
		"sig only": func(p *Public) { p.KEM = nil },
	} {
		q := a.Public()
		change(&q)
		if !errors.Is(q.VerifyKEM(), ErrBadKEM) {
			t.Errorf("%s: tampered key accepted", name)
		}
	}
}

func TestLearnKEM(t *testing.T) {
	home(t)
	a, _ := New("a")
	b, _ := New("b")
	cs := Contacts{"a": {Name: "a", Key: a.Public().Classical(), Paired: time.Now()}}
	if err := cs.Save(); err != nil {
		t.Fatal(err)
	}
	bad := a.Public()
	bad.KEMSig = bytes.Clone(bad.KEMSig)
	bad.KEMSig[0] ^= 1
	if _, err := LearnKEM(bad); err == nil {
		t.Fatal("unsigned key learned")
	}
	if _, err := LearnKEM(b.Public()); err == nil {
		t.Fatal("stranger's key learned")
	}
	if ok, err := LearnKEM(a.Public()); !ok || err != nil {
		t.Fatal(ok, err)
	}
	cs, _ = LoadContacts()
	if !cs["a"].PQ() || cs["a"].PQSince.IsZero() {
		t.Fatal("not pinned")
	}
	if ok, err := LearnKEM(a.Public()); ok || err != nil {
		t.Fatal("learned twice", ok, err)
	}
	// A different, validly signed key for the same identity is refused.
	a2 := *a
	a2.KEMSeed = bytes.Repeat([]byte{7}, 64)
	if _, err := LearnKEM(a2.Public()); !errors.Is(err, ErrKEMChanged) {
		t.Fatal(err)
	}
}
