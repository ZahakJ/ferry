package msg

import (
	"crypto/ecdh"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"

	"github.com/ZahakJ/ferry/internal/hybrid"
	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/policy"
)

// Mailbox envelopes wait at the rendezvous, which cannot read them, until
// the recipient comes online. Inside every envelope is a Message signed
// with the sender's Ed25519 key and addressed to the recipient's key ID.
//
// Version 2 (binary, first byte 0x02) is sealed to the recipient's X25519
// and ML-KEM-768 keys at once:
//
//	off   len   field
//	0     1     0x02
//	1     12    sender key ID (Public.ID, ASCII)
//	13    32    sender's fresh ephemeral X25519 public key E
//	45    1088  ML-KEM-768 ciphertext to the recipient's encapsulation key
//	1133  1184  sender's own ML-KEM-768 encapsulation key
//	2317  64    sender's Ed25519 signature over it (Public.KEMSig)
//	2381  24    XChaCha20-Poly1305 nonce
//	2405  ...   ciphertext of the signed Message (JSON), 16-byte tag
//
// The key is hybrid.Derive(salt = transcript, ikm = ML-KEM secret ‖
// X25519(E, recipient) ‖ X25519(sender, recipient)), with the transcript
// hashing both identities, the recipient's ML-KEM key, E and the
// ciphertext. The ML-KEM term makes it post-quantum; the ephemeral term
// means stealing the sender's keys later does not open it; the static
// term keeps the version 1 property that only these two contacts could
// have made the key. The whole header is authenticated as associated
// data. Stealing the recipient's keys does open recorded envelopes: a
// mailbox has no recipient forward secrecy. Live delivery is preferred.
//
// Version 1 (JSON) is the classical format of older ferries: a static
// X25519 key between the two contacts. It is still read, and still sent
// to contacts whose ML-KEM key is unknown, carrying our own signed ML-KEM
// key in field "q" so an updated recipient learns it.

type envelope struct {
	V     int       `json:"v"`
	From  string    `json:"k"` // sender key ID, to pick the right contact
	Nonce []byte    `json:"n"`
	CT    []byte    `json:"c"`
	Q     *announce `json:"q,omitempty"` // ignored by older ferries
}

type announce struct {
	KEM []byte `json:"kem"`
	Sig []byte `json:"sig"`
}

const (
	v2         = 0x02
	idLen      = 12
	offEph     = 1 + idLen
	offCT      = offEph + 32
	offOwnKEM  = offCT + mlkem.CiphertextSize768
	offOwnSig  = offOwnKEM + mlkem.EncapsulationKeySize768
	offNonce   = offOwnSig + 64
	headerSize = offNonce + chacha20poly1305.NonceSizeX
)

func boxKey(id *keys.Identity, peer keys.Public) ([]byte, error) {
	shared, err := id.Shared(peer)
	if err != nil {
		return nil, err
	}
	a, b := id.Public().ID(), peer.ID()
	if a > b {
		a, b = b, a
	}
	k := make([]byte, 32)
	_, err = io.ReadFull(hkdf.New(sha256.New, shared, []byte(a+"\x00"+b), []byte("ferry mailbox v1")), k)
	return k, err
}

// Seal signs m and seals it for to: version 2 if to's ML-KEM key is known,
// version 1 otherwise (see PQ).
func Seal(id *keys.Identity, to keys.Public, m *Message) ([]byte, error) {
	m.Sign(id)
	plain, _ := json.Marshal(m)
	if to.HasKEM() {
		if err := to.VerifyKEM(); err != nil {
			return nil, err
		}
		eph, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		nonce := make([]byte, chacha20poly1305.NonceSizeX)
		rand.Read(nonce)
		return sealV2(id, to, plain, eph, func(ek *mlkem.EncapsulationKey768) ([]byte, []byte, error) {
			ss, ct := ek.Encapsulate()
			return ss, ct, nil
		}, nonce)
	}
	if policy.Strict() {
		return nil, policy.ErrNotHybrid
	}
	return sealV1(id, to, plain)
}

// PQ reports whether Seal would use the post-quantum format for to.
func PQ(to keys.Public) bool { return to.HasKEM() }

func sealV1(id *keys.Identity, to keys.Public, plain []byte) ([]byte, error) {
	k, err := boxKey(id, to)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	rand.Read(nonce)
	me := id.Public()
	from := me.ID()
	ad := []byte("ferry mbox v1\x00" + from + "\x00" + to.ID())
	e := envelope{V: 1, From: from, Nonce: nonce, CT: aead.Seal(nil, nonce, plain, ad)}
	if me.HasKEM() {
		e.Q = &announce{KEM: me.KEM, Sig: me.KEMSig}
	}
	return json.Marshal(e)
}

func v2Salt(from, to keys.Public, eph, ct []byte) []byte {
	return hybrid.Transcript([]byte("ferry mailbox v2"),
		from.Sign, from.Box, to.Sign, to.Box, to.KEM, eph, ct)
}

func v2AD(header []byte, from, to string) []byte {
	return append([]byte("ferry mbox v2\x00"+from+"\x00"+to+"\x00"), header...)
}

type encapsulator func(*mlkem.EncapsulationKey768) (ss, ct []byte, err error)

func sealV2(id *keys.Identity, to keys.Public, plain []byte, eph *ecdh.PrivateKey, encap encapsulator, nonce []byte) ([]byte, error) {
	me := id.Public()
	if !me.HasKEM() {
		return nil, errors.New("this identity has no post-quantum key")
	}
	ek, err := mlkem.NewEncapsulationKey768(to.KEM)
	if err != nil {
		return nil, err
	}
	rb, err := ecdh.X25519().NewPublicKey(to.Box)
	if err != nil {
		return nil, err
	}
	ssE, err := eph.ECDH(rb)
	if err != nil {
		return nil, err
	}
	ssS, err := id.Shared(to)
	if err != nil {
		return nil, err
	}
	ssK, ct, err := encap(ek)
	if err != nil {
		return nil, err
	}
	from := me.ID()
	if len(from) != idLen || len(nonce) != chacha20poly1305.NonceSizeX {
		return nil, errors.New("bad envelope parameters")
	}
	epub := eph.PublicKey().Bytes()
	k := hybrid.Derive(v2Salt(me, to, epub, ct), "ferry mailbox v2", ssK, ssE, ssS)
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 0, headerSize+len(plain)+aead.Overhead())
	out = append(out, v2)
	out = append(out, from...)
	out = append(out, epub...)
	out = append(out, ct...)
	out = append(out, me.KEM...)
	out = append(out, me.KEMSig...)
	out = append(out, nonce...)
	if len(out) != headerSize {
		return nil, errors.New("bad envelope header")
	}
	return aead.Seal(out, nonce, plain, v2AD(out, from, to.ID())), nil
}

// ErrNotForUs means an envelope is from no contact we know, or not ours.
var ErrNotForUs = errors.New("envelope is not from a known contact")

// ErrDowngrade means a classical (version 1) envelope came from a contact
// pinned to post-quantum envelopes, written after the pin.
var ErrDowngrade = errors.New("classical-only envelope from a contact known to support post-quantum envelopes: refused")

// ErrClassical means a classical-only (version 1) envelope arrived while
// the hybrid-only policy is in force: it is authentic but withheld.
var ErrClassical = errors.New("classical-only (version 1) envelope: withheld, this ferry is hybrid-only; the sender needs an updated ferry")

// Opened is a verified envelope.
type Opened struct {
	Msg  *Message
	From keys.Contact
	// PQ is true for a version 2 envelope.
	PQ bool
	// Learn, if set, is the sender's identity with an ML-KEM key ferry did
	// not know yet, validly signed; the caller should record it with
	// keys.LearnKEM, which pins the contact.
	Learn *keys.Public
}

// Open unseals and verifies an envelope from one of our contacts. With
// ErrDowngrade or keys.ErrKEMChanged the envelope was authentic but is
// refused by policy; Open then also returns it, so it can be kept aside
// for the owner rather than destroyed.
func Open(id *keys.Identity, contacts keys.Contacts, data []byte) (*Opened, error) {
	if len(data) > 0 && data[0] == v2 {
		return openV2(id, contacts, data)
	}
	return openV1(id, contacts, data)
}

func findContact(contacts keys.Contacts, from string) (keys.Contact, bool) {
	for _, c := range contacts {
		if c.Key.ID() == from {
			return c, true
		}
	}
	return keys.Contact{}, false
}

func openV1(id *keys.Identity, contacts keys.Contacts, data []byte) (*Opened, error) {
	var e envelope
	if err := json.Unmarshal(data, &e); err != nil || e.V != 1 {
		return nil, ErrNotForUs
	}
	from, found := findContact(contacts, e.From)
	if !found {
		return nil, ErrNotForUs
	}
	k, err := boxKey(id, from.Key)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return nil, err
	}
	if len(e.Nonce) != aead.NonceSize() {
		return nil, ErrNotForUs
	}
	ad := []byte("ferry mbox v1\x00" + e.From + "\x00" + id.Public().ID())
	plain, err := aead.Open(nil, e.Nonce, e.CT, ad)
	if err != nil {
		return nil, ErrNotForUs
	}
	var m Message
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, err
	}
	if err := m.Verify(from.Key, id.Public()); err != nil {
		return nil, err
	}
	o := &Opened{Msg: &m, From: from}
	// The announcement sits outside the AEAD, so only its own signature
	// vouches for it; one that does not verify is ignored.
	var ann *keys.Public
	if e.Q != nil {
		p := from.Key.Classical()
		p.KEM, p.KEMSig = e.Q.KEM, e.Q.Sig
		if p.VerifyKEM() == nil && p.HasKEM() {
			ann = &p
		}
	}
	if policy.Strict() {
		// Hybrid-only: no classical envelope is delivered, pinned contact
		// or not. It is authentic, so it is returned to be kept aside, and
		// its signed key announcement can still be learned.
		if !from.PQ() {
			o.Learn = ann
		}
		return o, ErrClassical
	}
	if from.PQ() {
		// A sender that announces the key we pinned runs a post-quantum
		// ferry that has not learned our key yet; anything else written
		// after the pin is a downgrade.
		sameKey := ann != nil && string(ann.KEM) == string(from.Key.KEM)
		if !sameKey && !m.Time().Before(from.PQSince) {
			// Authentic, so returned for the caller to keep aside.
			return o, ErrDowngrade
		}
		return o, nil
	}
	o.Learn = ann
	return o, nil
}

func openV2(id *keys.Identity, contacts keys.Contacts, data []byte) (*Opened, error) {
	if len(data) < headerSize+chacha20poly1305.Overhead {
		return nil, ErrNotForUs
	}
	fromID := string(data[1:offEph])
	from, found := findContact(contacts, fromID)
	if !found {
		return nil, ErrNotForUs
	}
	dk, err := id.KEM()
	if err != nil {
		return nil, err
	}
	me := id.Public()
	epub, ct := data[offEph:offCT], data[offCT:offOwnKEM]
	ann := from.Key.Classical()
	ann.KEM = append([]byte(nil), data[offOwnKEM:offOwnSig]...)
	ann.KEMSig = append([]byte(nil), data[offOwnSig:offNonce]...)
	nonce, body := data[offNonce:headerSize], data[headerSize:]

	eph, err := ecdh.X25519().NewPublicKey(epub)
	if err != nil {
		return nil, ErrNotForUs
	}
	mine, err := ecdh.X25519().NewPrivateKey(id.BoxKey)
	if err != nil {
		return nil, err
	}
	ssE, err := mine.ECDH(eph)
	if err != nil {
		return nil, ErrNotForUs
	}
	ssS, err := id.Shared(from.Key)
	if err != nil {
		return nil, ErrNotForUs
	}
	ssK, err := dk.Decapsulate(ct)
	if err != nil {
		return nil, ErrNotForUs
	}
	k := hybrid.Derive(v2Salt(from.Key, me, epub, ct), "ferry mailbox v2", ssK, ssE, ssS)
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return nil, err
	}
	plain, err := aead.Open(nil, nonce, body, v2AD(data[:headerSize], fromID, me.ID()))
	if err != nil {
		return nil, ErrNotForUs
	}
	var m Message
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, err
	}
	if err := m.Verify(from.Key, me); err != nil {
		return nil, err
	}
	// The sender's ML-KEM key is bound to its identity by its own Ed25519
	// signature. The AEAD alone would not do it: someone holding our keys
	// could compute every DH term and forge the header (key-compromise
	// impersonation); it is the Ed25519 signatures, on this key and on the
	// message inside, that stop that.
	if err := ann.VerifyKEM(); err != nil {
		return nil, err
	}
	o := &Opened{Msg: &m, From: from, PQ: true}
	switch {
	case !from.PQ():
		o.Learn = &ann
	case string(from.Key.KEM) != string(ann.KEM):
		// Authentic, so returned for the caller to keep aside.
		return o, keys.ErrKEMChanged
	}
	return o, nil
}
