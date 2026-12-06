// Package keys holds this machine's long-term identity and the contacts it
// has paired with.
//
// An identity is three keys: Ed25519 for signing, X25519 for agreeing a
// pairwise secret with each contact, and ML-KEM-768 so that secrets sealed
// to this machine also resist a future quantum computer. All live in one
// file, readable only by the owner.
//
// The ML-KEM encapsulation key is published signed by the Ed25519 key
// (Public.KEMSig), so wherever ferry learns it — pairing, a live session,
// a mailbox envelope — it is bound to the identity that holds it. A contact
// whose ML-KEM key is known is "post-quantum pinned": from then on ferry
// refuses classical-only sessions and envelopes with it.
package keys

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/ZahakJ/ferry/internal/rv"
)

// Public is what a peer learns about us when we pair.
type Public struct {
	Name string `json:"name"`
	Sign []byte `json:"sign"` // Ed25519 public key
	Box  []byte `json:"box"`  // X25519 public key
	// Peer is the libp2p peer ID this identity answers on at the rendezvous.
	Peer string `json:"peer,omitempty"`
	// KEM is the ML-KEM-768 encapsulation key, and KEMSig the Ed25519
	// signature binding it to Sign and Box. Both are empty for a peer
	// running a ferry from before post-quantum support.
	KEM    []byte `json:"kem,omitempty"`
	KEMSig []byte `json:"kem_sig,omitempty"`
}

// HasKEM reports whether p carries an ML-KEM key. It does not check the
// signature; keys from the network must pass VerifyKEM first.
func (p Public) HasKEM() bool { return len(p.KEM) > 0 }

func kemSigBytes(sign, box, kem []byte) []byte {
	b := []byte("ferry kem key v1\x00")
	for _, x := range [][]byte{sign, box, kem} {
		b = append(b, byte(len(x)>>8), byte(len(x)))
		b = append(b, x...)
	}
	return b
}

// ErrBadKEM means a peer's ML-KEM key is malformed or not signed by its
// identity key.
var ErrBadKEM = errors.New("post-quantum key is not validly signed by its identity")

// VerifyKEM checks that p's ML-KEM key, if any, is well formed and signed
// by p's Ed25519 key. A Public without one verifies trivially.
func (p Public) VerifyKEM() error {
	if len(p.KEM) == 0 && len(p.KEMSig) == 0 {
		return nil
	}
	if len(p.Sign) != ed25519.PublicKeySize || len(p.KEM) != mlkem.EncapsulationKeySize768 {
		return ErrBadKEM
	}
	if _, err := mlkem.NewEncapsulationKey768(p.KEM); err != nil {
		return ErrBadKEM
	}
	if !ed25519.Verify(p.Sign, kemSigBytes(p.Sign, p.Box, p.KEM), p.KEMSig) {
		return ErrBadKEM
	}
	return nil
}

// Classical returns p without its post-quantum fields: exactly what a
// ferry from before post-quantum support would see and sign.
func (p Public) Classical() Public {
	p.KEM, p.KEMSig = nil, nil
	return p
}

// ID is a short, stable fingerprint of a public identity.
func (p Public) ID() string {
	h := sha256.Sum256(append(append([]byte("ferry id\x00"), p.Sign...), p.Box...))
	return base64.RawURLEncoding.EncodeToString(h[:9])
}

// Identity is this machine's secret key pair.
type Identity struct {
	Name    string             `json:"name"`
	SignKey ed25519.PrivateKey `json:"sign_key"`
	BoxKey  []byte             `json:"box_key"`
	// KEMSeed is the 64-byte ML-KEM-768 decapsulation key seed (d ‖ z).
	KEMSeed []byte    `json:"kem_seed,omitempty"`
	Created time.Time `json:"created"`
}

// Public returns the shareable half of the identity.
func (id *Identity) Public() Public {
	bk, _ := ecdh.X25519().NewPrivateKey(id.BoxKey)
	p, _ := rv.PeerID(id.SignKey)
	pub := Public{
		Name: id.Name,
		Sign: id.SignKey.Public().(ed25519.PublicKey),
		Box:  bk.PublicKey().Bytes(),
		Peer: p.String(),
	}
	if dk, err := id.KEM(); err == nil {
		pub.KEM = dk.EncapsulationKey().Bytes()
		pub.KEMSig = ed25519.Sign(id.SignKey, kemSigBytes(pub.Sign, pub.Box, pub.KEM))
	}
	return pub
}

// KEM returns the ML-KEM-768 decapsulation key.
func (id *Identity) KEM() (*mlkem.DecapsulationKey768, error) {
	if len(id.KEMSeed) != mlkem.SeedSize {
		return nil, errors.New("identity has no post-quantum key")
	}
	return mlkem.NewDecapsulationKey768(id.KEMSeed)
}

// kemSeedFor derives the ML-KEM seed from the Ed25519 seed. Every
// identity's ML-KEM key comes from it, new or upgraded, so the key can
// always be rebuilt: if an older ferry rewrites identity.json without
// kem_seed, the next load derives the very same key, and contacts that
// pinned it can still reach this machine.
func kemSeedFor(sk ed25519.PrivateKey) []byte {
	seed, err := hkdf.Key(sha256.New, sk.Seed(), nil, "ferry mlkem-768 seed from ed25519 v1", mlkem.SeedSize)
	if err != nil {
		panic(err)
	}
	return seed
}

// upgradeKEM gives an identity made before post-quantum support (or
// rewritten by an older ferry) its ML-KEM key. It reports whether
// anything changed.
func (id *Identity) upgradeKEM() bool {
	if len(id.KEMSeed) == mlkem.SeedSize {
		return false
	}
	id.KEMSeed = kemSeedFor(id.SignKey)
	return true
}

// Shared returns the X25519 shared secret with a peer.
func (id *Identity) Shared(peer Public) ([]byte, error) {
	priv, err := ecdh.X25519().NewPrivateKey(id.BoxKey)
	if err != nil {
		return nil, err
	}
	pub, err := ecdh.X25519().NewPublicKey(peer.Box)
	if err != nil {
		return nil, err
	}
	return priv.ECDH(pub)
}

// New makes a fresh identity.
func New(name string) (*Identity, error) {
	_, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	bk, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return &Identity{Name: name, SignKey: sk, BoxKey: bk.Bytes(), KEMSeed: kemSeedFor(sk), Created: time.Now().UTC()}, nil
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// CheckName reports whether s can be used as a contact or machine name.
func CheckName(s string) error {
	if !nameRE.MatchString(s) {
		return fmt.Errorf("%q is not a usable name: use 1-32 lowercase letters, digits, - or _", s)
	}
	return nil
}

// DefaultName guesses a name for this machine from the user and host names.
func DefaultName() string {
	u := strings.ToLower(os.Getenv("USER"))
	if u == "" {
		u = "me"
	}
	s := regexp.MustCompile(`[^a-z0-9_-]`).ReplaceAllString(u, "")
	if s == "" || CheckName(s) != nil {
		return "me"
	}
	return s
}

// Dir is where ferry keeps its state. FERRY_HOME overrides it.
func Dir() string {
	if d := os.Getenv("FERRY_HOME"); d != "" {
		return d
	}
	if d, err := os.UserConfigDir(); err == nil {
		return filepath.Join(d, "ferry")
	}
	return filepath.Join(os.Getenv("HOME"), ".ferry")
}

func identityPath() string { return filepath.Join(Dir(), "identity.json") }
func contactsPath() string { return filepath.Join(Dir(), "contacts.json") }

// ErrNoIdentity means ferry has not been set up on this machine yet.
var ErrNoIdentity = errors.New("no identity yet")

func lockPath() string { return filepath.Join(Dir(), ".lock") }

// withLock runs f holding an exclusive lock on the state directory, so
// read-modify-write cycles of identity.json and contacts.json from
// different processes (the background agent, `ferry pair`...) never lose
// each other's changes. It is not reentrant.
// errNoLock means the lock file cannot be created: the state directory is
// read-only. Readers then go ahead without the lock; writers fail anyway.
var errNoLock = errors.New("state directory is read-only")

func withLock(f func() error) error {
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return err
	}
	fh, err := os.OpenFile(lockPath(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EROFS) {
			return fmt.Errorf("%w: %v", errNoLock, err)
		}
		return err
	}
	defer fh.Close()
	if err := syscall.Flock(int(fh.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(fh.Fd()), syscall.LOCK_UN)
	return f()
}

func loadRaw() (*Identity, error) {
	b, err := os.ReadFile(identityPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoIdentity
	}
	if err != nil {
		return nil, err
	}
	var id Identity
	if err := json.Unmarshal(b, &id); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", identityPath(), err)
	}
	if len(id.SignKey) != ed25519.PrivateKeySize || len(id.BoxKey) != 32 {
		return nil, fmt.Errorf("%s is damaged: bad key length", identityPath())
	}
	if len(id.KEMSeed) != 0 && len(id.KEMSeed) != mlkem.SeedSize {
		return nil, fmt.Errorf("%s is damaged: bad post-quantum key length", identityPath())
	}
	return &id, nil
}

// Load reads the identity, or returns ErrNoIdentity. An identity without
// an ML-KEM key gets its derived one, stored in the same file with the
// same owner-only permissions.
func Load() (*Identity, error) {
	id, err := loadRaw()
	if err != nil || len(id.KEMSeed) != 0 {
		return id, err
	}
	err = withLock(func() error {
		cur, err := loadRaw()
		if err != nil {
			return err
		}
		id = cur
		if id.upgradeKEM() {
			return Save(id)
		}
		return nil
	})
	if err != nil && id != nil {
		// Could not store it; the derived key is the same next time.
		id.upgradeKEM()
		return id, nil
	}
	return id, err
}

// LoadOrCreate reads the identity, making one on first use.
// created reports whether it was just made.
func LoadOrCreate() (id *Identity, created bool, err error) {
	err = withLock(func() error {
		id, err = loadRaw()
		if errors.Is(err, ErrNoIdentity) {
			if id, err = New(DefaultName()); err != nil {
				return err
			}
			created = true
			return Save(id)
		}
		if err != nil {
			return err
		}
		if id.upgradeKEM() {
			Save(id)
		}
		return nil
	})
	if errors.Is(err, errNoLock) {
		// Read-only state: read without the lock; nothing is written.
		if id, err = loadRaw(); err == nil {
			id.upgradeKEM()
			return id, false, nil
		}
	}
	return id, created, err
}

// UpdateIdentity changes the stored identity under the state lock.
func UpdateIdentity(f func(*Identity) error) error {
	return withLock(func() error {
		id, err := loadRaw()
		if err != nil {
			return err
		}
		id.upgradeKEM()
		if err := f(id); err != nil {
			return err
		}
		return Save(id)
	})
}

// Save writes the identity with owner-only permissions. Callers that
// read, change and write it should use UpdateIdentity.
func Save(id *Identity) error {
	b, err := json.MarshalIndent(id, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(identityPath(), b)
}

// Contact is a paired peer.
type Contact struct {
	Name   string    `json:"name"` // our local name for them
	Key    Public    `json:"key"`
	Paired time.Time `json:"paired"`
	// PQSince is when ferry first learned this contact's ML-KEM key.
	// From then on it is pinned: classical-only sessions and envelopes
	// with it are refused.
	PQSince time.Time `json:"pq_since,omitzero"`
}

// PQ reports whether c is pinned to post-quantum key exchange.
func (c Contact) PQ() bool { return c.Key.HasKEM() }

// ErrKEMChanged means a contact presented an ML-KEM key other than the
// one already recorded.
var ErrKEMChanged = errors.New("contact's post-quantum key changed")

// LearnKEM records the ML-KEM key of the contact holding p.Sign, pinning
// it to post-quantum exchange. It reports whether the contact was newly
// pinned. p must carry a validly signed key.
func LearnKEM(p Public) (bool, error) {
	if !p.HasKEM() {
		return false, nil
	}
	if err := p.VerifyKEM(); err != nil {
		return false, err
	}
	learned := false
	err := UpdateContacts(func(cs Contacts) error {
		c, ok := cs.ByKey(p.Sign)
		if !ok || string(c.Key.Box) != string(p.Box) {
			return errors.New("not a contact")
		}
		if c.Key.HasKEM() {
			if string(c.Key.KEM) != string(p.KEM) {
				return fmt.Errorf("%w for %s", ErrKEMChanged, c.Name)
			}
			return nil
		}
		c.Key.KEM, c.Key.KEMSig = p.KEM, p.KEMSig
		c.PQSince = time.Now().UTC()
		cs[c.Name] = c
		learned = true
		return nil
	})
	return learned, err
}

// UpdateContacts reads the address book, lets f change it, and writes it
// back, all under the state lock.
func UpdateContacts(f func(Contacts) error) error {
	return withLock(func() error {
		cs, err := LoadContacts()
		if err != nil {
			return err
		}
		if err := f(cs); err != nil {
			return err
		}
		return cs.Save()
	})
}

// Contacts is the address book, keyed by local name.
type Contacts map[string]Contact

// LoadContacts reads the address book. A missing file is an empty book.
func LoadContacts() (Contacts, error) {
	b, err := os.ReadFile(contactsPath())
	if errors.Is(err, os.ErrNotExist) {
		return Contacts{}, nil
	}
	if err != nil {
		return nil, err
	}
	c := Contacts{}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", contactsPath(), err)
	}
	return c, nil
}

// Save writes the address book. Callers that read, change and write it
// should use UpdateContacts.
func (c Contacts) Save() error {
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(contactsPath(), b)
}

// Names returns contact names in order.
func (c Contacts) Names() []string {
	out := make([]string, 0, len(c))
	for n := range c {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ByKey finds the contact holding a public key.
func (c Contacts) ByKey(sign []byte) (Contact, bool) {
	for _, k := range c {
		if string(k.Key.Sign) == string(sign) {
			return k, true
		}
	}
	return Contact{}, false
}

// FreeName returns want, or want-2, want-3... if it is taken by another key.
func (c Contacts) FreeName(want string, key Public) string {
	if CheckName(want) != nil {
		want = "friend"
	}
	n := want
	for i := 2; ; i++ {
		k, taken := c[n]
		if !taken || string(k.Key.Sign) == string(key.Sign) {
			return n
		}
		n = fmt.Sprintf("%s-%d", want, i)
	}
}

// writeFile replaces path atomically, readable only by the owner.
func writeFile(path string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
