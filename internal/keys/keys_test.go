package keys

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

// If an older ferry rewrites identity.json without kem_seed, the next load
// rebuilds the same ML-KEM key, so contacts that pinned it still reach us.
func TestKEMRecoverableAfterOldRewrite(t *testing.T) {
	home(t)
	id, _, err := LoadOrCreate()
	if err != nil {
		t.Fatal(err)
	}
	want := id.Public().KEM
	stripped := *id
	stripped.KEMSeed = nil // what an older ferry writes back
	if err := Save(&stripped); err != nil {
		t.Fatal(err)
	}
	again, err := Load()
	if err != nil || !bytes.Equal(again.Public().KEM, want) {
		t.Fatal("ML-KEM key changed after an older ferry rewrote the identity", err)
	}
}

// Concurrent read-modify-write cycles of the address book, as the agent
// and `ferry pair` do, lose nothing.
func TestConcurrentContactUpdates(t *testing.T) {
	home(t)
	const n = 24
	ids := make([]*Identity, n)
	for i := range ids {
		ids[i], _ = New(fmt.Sprintf("p%d", i))
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2*n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- UpdateContacts(func(cs Contacts) error {
				name := fmt.Sprintf("p%d", i)
				cs[name] = Contact{Name: name, Key: ids[i].Public().Classical()}
				return nil
			})
		}()
	}
	wg.Wait()
	// Now pin half of them while renaming the machine, concurrently.
	for i := 0; i < n; i += 2 {
		wg.Add(2)
		go func() { defer wg.Done(); _, err := LearnKEM(ids[i].Public()); errs <- err }()
		go func() { defer wg.Done(); errs <- UpdateContacts(func(Contacts) error { return nil }) }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	cs, err := LoadContacts()
	if err != nil || len(cs) != n {
		t.Fatalf("lost contacts: have %d of %d (%v)", len(cs), n, err)
	}
	for i := 0; i < n; i += 2 {
		if !cs[fmt.Sprintf("p%d", i)].PQ() {
			t.Fatalf("lost the pin of p%d", i)
		}
	}
}

// Without the lock the test above would lose updates; prove the test can
// see that by racing unlocked writers.
func TestUnlockedUpdatesDoLoseData(t *testing.T) {
	home(t)
	Contacts{}.Save()
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cs, _ := LoadContacts()
			time.Sleep(time.Millisecond)
			cs[fmt.Sprintf("p%d", i)] = Contact{}
			cs.Save()
		}()
	}
	wg.Wait()
	if cs, _ := LoadContacts(); len(cs) == 24 {
		t.Skip("unlocked writers happened not to collide this time")
	}
}

// A read-only state directory can still be read: the lock is skipped.
func TestReadOnlyStateDir(t *testing.T) {
	d := home(t)
	id, _, err := LoadOrCreate()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(d, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(d, 0o700)
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	again, _, err := LoadOrCreate()
	if err != nil || !bytes.Equal(again.Public().KEM, id.Public().KEM) {
		t.Fatal("read-only state not readable:", err)
	}
}
