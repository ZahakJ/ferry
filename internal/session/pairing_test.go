package session

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net"
	"testing"

	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/secure"
)

// oldPublic and oldIntro are the pairing types of ferry before
// post-quantum support (commit 1830ae2).
type oldPublic struct {
	Name string `json:"name"`
	Sign []byte `json:"sign"`
	Box  []byte `json:"box"`
	Peer string `json:"peer,omitempty"`
}

type oldIntro struct {
	Key oldPublic `json:"key"`
	Sig []byte    `json:"sig"`
}

func oldIntroBytes(binding []byte, k oldPublic) []byte {
	b, _ := json.Marshal(k)
	return append(append([]byte("ferry introduce v1\x00"), binding...), b...)
}

func sessions(t *testing.T) (*Session, *Session) {
	x, y := net.Pipe()
	k := make([]byte, 32)
	a, _ := secure.FromPAKE(x, k, []byte("t"), true)
	b, _ := secure.FromPAKE(y, k, []byte("t"), false)
	return &Session{Conn: a}, &Session{Conn: b}
}

func TestIntroduceCarriesKEM(t *testing.T) {
	a, _ := keys.New("a")
	b, _ := keys.New("b")
	sa, sb := sessions(t)
	got := make(chan keys.Public, 1)
	go func() { p, _ := Introduce(sb, b); got <- p }()
	pa, err := Introduce(sa, a)
	pb := <-got
	if err != nil || pa.VerifyKEM() != nil || !pa.HasKEM() || !pb.HasKEM() {
		t.Fatal("ML-KEM keys not exchanged at pairing", err)
	}
}

// An older ferry decodes our introduction without the ML-KEM fields and
// checks the signature over what it decoded: that must verify.
func TestIntroduceToOldPeer(t *testing.T) {
	a, _ := keys.New("a")
	pub := a.Public()
	wire, _ := json.Marshal(introduction{Key: pub, Sig: ed25519.Sign(a.SignKey, introBytes([]byte("bind"), pub))})
	var in oldIntro
	if err := json.Unmarshal(wire, &in); err != nil {
		t.Fatal(err)
	}
	if !ed25519.Verify(in.Key.Sign, oldIntroBytes([]byte("bind"), in.Key), in.Sig) {
		t.Fatal("an older ferry would reject our introduction")
	}
}

// And we accept an older ferry's introduction, as classical.
func TestIntroduceFromOldPeer(t *testing.T) {
	a, _ := keys.New("a")
	p := a.Public()
	old := oldPublic{Name: p.Name, Sign: p.Sign, Box: p.Box, Peer: p.Peer}
	wire, _ := json.Marshal(oldIntro{Key: old, Sig: ed25519.Sign(a.SignKey, oldIntroBytes([]byte("bind"), old))})
	var in introduction
	json.Unmarshal(wire, &in)
	if !ed25519.Verify(in.Key.Sign, introBytes([]byte("bind"), in.Key), in.Sig) || in.Key.HasKEM() {
		t.Fatal("older ferry's introduction rejected")
	}
}

// Pairing again with a pinned contact must not quietly drop its ML-KEM key.
func TestRememberKeepsPin(t *testing.T) {
	t.Setenv("FERRY_HOME", t.TempDir())
	a, _ := keys.New("a")
	if _, err := Remember("a", a.Public()); err != nil {
		t.Fatal(err)
	}
	cs, _ := keys.LoadContacts()
	if !cs["a"].PQ() || cs["a"].PQSince.IsZero() {
		t.Fatal("not pinned at pairing")
	}
	if _, err := Remember("a", a.Public().Classical()); !errors.Is(err, secure.ErrDowngrade) {
		t.Fatal("classical re-pairing accepted:", err)
	}
	cs, _ = keys.LoadContacts()
	if !cs["a"].PQ() {
		t.Fatal("pin lost")
	}
	// A classical contact upgrades by pairing again.
	b, _ := keys.New("b")
	Remember("b", b.Public().Classical())
	if _, err := Remember("b", b.Public()); err != nil {
		t.Fatal(err)
	}
	cs, _ = keys.LoadContacts()
	if !cs["b"].PQ() {
		t.Fatal("re-pairing did not pin")
	}
}
