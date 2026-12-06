package session

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"net"
	"path/filepath"
	"testing"

	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/pair"
	"github.com/ZahakJ/ferry/internal/policy"
	"github.com/ZahakJ/ferry/internal/secure"
)

// Code sessions must complete the ML-KEM rekey with link sealing, or fail.
func TestStrictCodeSessionRefusesClassical(t *testing.T) {
	for _, c := range []struct{ pq, link bool }{{false, false}, {true, false}} {
		if _, err := runCode(nil, pair.Code{}, PurposePair, nil, true, c.pq, c.link); !errors.Is(err, policy.ErrClassicalPeer) {
			t.Fatalf("code session pq=%v link=%v: %v", c.pq, c.link, err)
		}
	}
}

// Pairing must exchange signed ML-KEM keys: an older ferry's introduction
// is refused, and so is storing a contact without one.
func TestStrictPairingRefusesClassical(t *testing.T) {
	a, _ := keys.New("a")
	b, _ := keys.New("b")
	sa, sb := sessions(t)
	p := b.Public()
	old := oldPublic{Name: p.Name, Sign: p.Sign, Box: p.Box, Peer: p.Peer}
	go func() {
		sb.Conn.SendJSON(oldIntro{Key: old, Sig: ed25519.Sign(b.SignKey, oldIntroBytes(sb.Conn.Binding, old))})
		var in introduction
		sb.Conn.RecvJSON(&in)
	}()
	if _, err := Introduce(sa, a); !errors.Is(err, policy.ErrClassicalPeer) {
		t.Fatalf("old introduction accepted: %v", err)
	}
	t.Setenv("FERRY_HOME", filepath.Join(t.TempDir(), "ferry"))
	if _, err := Remember("b", p.Classical()); !errors.Is(err, policy.ErrClassicalPeer) {
		t.Fatalf("classical contact stored: %v", err)
	}
	allowClassical(t)
	if _, err := Remember("b", p.Classical()); err != nil {
		t.Fatal("escape hatch:", err)
	}
}

// A contact paired classically (its machine ran an older ferry) upgrades
// without pairing again: once both machines run a current ferry, their
// first live session is hybrid even though neither knows the other's
// ML-KEM key, and each side learns and pins the other's signed key.
func TestStrictUpgradesClassicalContactWithoutRepairing(t *testing.T) {
	a, _ := keys.New("a")
	b, _ := keys.New("b")
	homeA := filepath.Join(t.TempDir(), "a")
	homeB := filepath.Join(t.TempDir(), "b")
	// Paired back when b ran an older ferry: each knows the other classically.
	for _, h := range []struct {
		home string
		peer *keys.Identity
	}{{homeA, b}, {homeB, a}} {
		t.Setenv("FERRY_HOME", h.home)
		allowClassical(t)
		if _, err := Remember(h.peer.Name, h.peer.Public().Classical()); err != nil {
			t.Fatal(err)
		}
		policy.SetAllowClassical(false)
	}
	contactIn := func(home, name string) keys.Contact {
		t.Setenv("FERRY_HOME", home)
		cs, err := keys.LoadContacts()
		if err != nil {
			t.Fatal(err)
		}
		return cs[name]
	}
	cb, ca := contactIn(homeA, "b"), contactIn(homeB, "a")
	if cb.PQ() || ca.PQ() {
		t.Fatal("contacts should start classical")
	}
	// Both now run this ferry, strict: a live session.
	x, y := net.Pipe()
	type res struct {
		c   *secure.Conn
		k   keys.Public
		err error
	}
	rb := make(chan res, 1)
	go func() {
		c, k, err := secure.Handshake(y, b, []byte("ctx"), false, func(keys.Public) (bool, error) { return ca.PQ(), nil })
		rb <- res{c, k, err}
	}()
	connA, keyB, err := secure.Handshake(x, a, []byte("ctx"), true, func(keys.Public) (bool, error) { return cb.PQ(), nil })
	r := <-rb
	if err != nil || r.err != nil || !connA.PQ || !r.c.PQ {
		t.Fatal("hybrid session between classical contacts failed:", err, r.err)
	}
	var notes []string
	e := &Endpoint{Notice: func(f string, _ ...any) { notes = append(notes, f) }}
	t.Setenv("FERRY_HOME", homeA)
	e.settle(cb, connA, keyB)
	t.Setenv("FERRY_HOME", homeB)
	e.settle(ca, r.c, r.k)
	cb, ca = contactIn(homeA, "b"), contactIn(homeB, "a")
	if !cb.PQ() || !bytes.Equal(cb.Key.KEM, b.Public().KEM) {
		t.Fatal("a did not pin b's ML-KEM key")
	}
	if !ca.PQ() || !bytes.Equal(ca.Key.KEM, a.Public().KEM) {
		t.Fatal("b did not pin a's ML-KEM key")
	}
}
