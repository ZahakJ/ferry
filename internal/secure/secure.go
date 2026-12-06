// Package secure turns a byte stream into a channel of sealed messages.
//
// Every message is a length-prefixed frame sealed with ChaCha20-Poly1305.
// Each direction has its own key, and the nonce is a message counter, so a
// frame cannot be replayed, reordered, reflected back, or dropped without
// the next one failing to open.
//
// The keys come from one of two handshakes:
//
//   - FromPAKE, after a pairing code has been agreed (see package pair);
//   - Handshake, between two contacts who already know each other's keys:
//     each side sends a fresh X25519 key, the initiator a fresh ML-KEM-768
//     key and the responder a ciphertext to it, all signed with each side's
//     long-term Ed25519 key over the whole transcript, so a recorded
//     session cannot be decrypted later, even by a quantum computer, and
//     nobody in the middle can splice in or strip the post-quantum part.
package secure

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/mlkem"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"

	"github.com/ZahakJ/ferry/internal/hybrid"
	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/policy"
	"github.com/ZahakJ/ferry/internal/rv"
)

// MaxMessage is the largest message a Conn carries.
const MaxMessage = 1 << 20

// Conn is a sealed message channel.
type Conn struct {
	rw         io.ReadWriter
	sendMu     sync.Mutex
	send, recv cipherState
	// Binding is a secret both sides share, unique to this session, for
	// deriving further keys and short authentication strings.
	Binding []byte
	// PQ is true when the session key also came from ML-KEM-768, so it
	// resists a future quantum computer; false for the classical exchange
	// kept for older peers.
	PQ bool
	// linkSend and linkRecv, when set, seal link data (CapLinkAEAD).
	linkMu             sync.Mutex
	linkSend, linkRecv []byte
}

// LinkKeys returns this side's send and receive keys for sealing link
// data, if both sides agreed to it in the hybrid handshake. It hands them
// out once: every link starts its sequence numbers at zero, so a second
// link under the same keys would reuse AES-GCM nonces. Later calls report
// ok false.
func (c *Conn) LinkKeys() (send, recv []byte, ok bool) {
	c.linkMu.Lock()
	defer c.linkMu.Unlock()
	send, recv, ok = c.linkSend, c.linkRecv, c.linkSend != nil
	c.linkSend, c.linkRecv = nil, nil
	return
}

type cipherState struct {
	aead interface {
		Seal(dst, nonce, plaintext, additionalData []byte) []byte
		Open(dst, nonce, ciphertext, additionalData []byte) ([]byte, error)
	}
	n uint64
}

func (c *cipherState) nonce() []byte {
	var b [chacha20poly1305.NonceSize]byte
	binary.BigEndian.PutUint64(b[4:], c.n)
	c.n++
	return b[:]
}

// ErrBadFrame means a frame failed to open: corrupted, replayed, or forged.
var ErrBadFrame = errors.New("message failed authentication")

// Send seals and writes one message.
func (c *Conn) Send(msg []byte) error {
	if len(msg) > MaxMessage {
		return fmt.Errorf("message of %d bytes is over the %d limit", len(msg), MaxMessage)
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return rv.WriteFrame(c.rw, c.send.aead.Seal(nil, c.send.nonce(), msg, nil))
}

// Recv reads and opens one message. It must not be called concurrently.
func (c *Conn) Recv() ([]byte, error) {
	b, err := rv.ReadFrame(c.rw, MaxMessage+chacha20poly1305.Overhead)
	if err != nil {
		return nil, err
	}
	m, err := c.recv.aead.Open(nil, c.recv.nonce(), b, nil)
	if err != nil {
		return nil, ErrBadFrame
	}
	return m, nil
}

// SendJSON sends v as JSON.
func (c *Conn) SendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Send(b)
}

// RecvJSON reads one JSON message into v.
func (c *Conn) RecvJSON(v any) error {
	b, err := c.Recv()
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func derive(secret, salt []byte, label string) []byte {
	out := make([]byte, 32)
	if _, err := io.ReadFull(hkdf.New(sha256.New, secret, salt, []byte(label)), out); err != nil {
		panic(err)
	}
	return out
}

func newConn(rw io.ReadWriter, secret, transcript []byte, initiator bool) (*Conn, error) {
	ki := derive(secret, transcript, "ferry secure v1 initiator")
	kr := derive(secret, transcript, "ferry secure v1 responder")
	if !initiator {
		ki, kr = kr, ki
	}
	c, err := fromKeys(rw, ki, kr)
	if err != nil {
		return nil, err
	}
	c.Binding = derive(secret, transcript, "ferry secure v1 binding")
	return c, nil
}

func fromKeys(rw io.ReadWriter, send, recv []byte) (*Conn, error) {
	s, err := chacha20poly1305.New(send)
	if err != nil {
		return nil, err
	}
	r, err := chacha20poly1305.New(recv)
	if err != nil {
		return nil, err
	}
	return &Conn{rw: rw, send: cipherState{aead: s}, recv: cipherState{aead: r}}, nil
}

// FromPAKE builds a Conn from a key agreed by a PAKE over transcript.
func FromPAKE(rw io.ReadWriter, key, transcript []byte, initiator bool) (*Conn, error) {
	return newConn(rw, key, transcript, initiator)
}

// CapHybrid names the hybrid X25519 + ML-KEM-768 key exchange.
const CapHybrid = "x25519-mlkem768/1"

// CapLinkAEAD names sealing every data-channel message of a link with
// AES-256-GCM under keys from the hybrid exchange (see package link). It
// is only valid together with CapHybrid.
const CapLinkAEAD = "link-aes256gcm/1"

// offered is what this ferry offers, in order.
var offered = []string{CapHybrid, CapLinkAEAD}

// hello is the first message of a contact handshake. Proto stays "ferry/1"
// and the post-quantum fields are optional, so a ferry from before them
// reads a hello from this one, ignores what it does not know, and the two
// fall back to the classical exchange.
type hello struct {
	Proto string      `json:"proto"`
	Key   keys.Public `json:"key"`
	Eph   []byte      `json:"eph"`
	Sig   []byte      `json:"sig,omitempty"`
	// Caps lists the key exchanges this side offers (initiator) or chose
	// (responder).
	Caps []string `json:"caps,omitempty"`
	// KemEK is the initiator's fresh ML-KEM-768 encapsulation key; KemCT
	// the responder's ciphertext to it.
	KemEK []byte `json:"kem_ek,omitempty"`
	KemCT []byte `json:"kem_ct,omitempty"`
}

func (h hello) offers(c string) bool {
	for _, x := range h.Caps {
		if x == c {
			return true
		}
	}
	return false
}

// ErrDowngrade means a contact known to support post-quantum key exchange
// answered with a classical-only one: an older ferry on their side, or
// someone in the middle stripping it. The session is refused.
var ErrDowngrade = errors.New("post-quantum key exchange missing with a peer known to support it: refusing a classical-only session")

// refusedProto is what a hybrid-only responder answers an initiator that
// offered only the classical exchange. A ferry from before post-quantum
// support reports "peer speaks ..., not ferry/1: one side needs updating".
const refusedProto = "ferry/1 hybrid-only: update this ferry"

var errNoLinkSeal = errors.New("the other side offers post-quantum key exchange but not sealed link data (" + CapLinkAEAD + "): it needs an updated ferry")

// Handshake authenticates a contact session. context binds the session to
// its carrier (for example both libp2p peer IDs). accept decides whether the
// peer's long-term key is welcome, and whether this peer must use the
// post-quantum exchange (requirePQ); it is called before any secret is
// derived.
//
// With a peer that offers it, the session key comes from both an ephemeral
// X25519 exchange and an ephemeral ML-KEM-768 encapsulation, and both
// Ed25519 signatures cover the whole transcript: protocol, capabilities,
// identities, every public value and the ciphertext. With an older peer it
// falls back to the classical exchange, which the returned Conn reports
// (PQ false); that fallback is refused when requirePQ is set, when the peer
// itself advertises a signed ML-KEM key, or under the hybrid-only policy
// (policy.Strict), which also requires sealed link data.
func Handshake(rw io.ReadWriter, me *keys.Identity, context []byte, initiator bool,
	accept func(keys.Public) (requirePQ bool, err error)) (*Conn, keys.Public, error) {

	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, keys.Public{}, err
	}
	mine := hello{Proto: "ferry/1", Key: me.Public(), Eph: eph.PublicKey().Bytes()}
	var dk *mlkem.DecapsulationKey768
	var theirs hello
	if initiator {
		dk, err = mlkem.GenerateKey768()
		if err != nil {
			return nil, keys.Public{}, err
		}
		mine.Caps, mine.KemEK = offered, dk.EncapsulationKey().Bytes()
		if err := exchange(rw, true, mine, &theirs); err != nil {
			return nil, keys.Public{}, err
		}
	} else {
		// The responder answers what the initiator offered, so it reads first.
		if err := readHello(rw, &theirs); err != nil {
			return nil, keys.Public{}, err
		}
	}
	if theirs.Proto != "ferry/1" {
		return nil, keys.Public{}, fmt.Errorf("peer speaks %q, not ferry/1: one side needs updating", theirs.Proto)
	}
	if len(theirs.Key.Sign) != ed25519.PublicKeySize {
		return nil, keys.Public{}, errors.New("peer sent a malformed key")
	}
	if err := theirs.Key.VerifyKEM(); err != nil {
		return nil, keys.Public{}, err
	}
	requirePQ, err := accept(theirs.Key)
	if err != nil {
		return nil, theirs.Key, err
	}
	// A peer that publishes a signed ML-KEM key runs a ferry that speaks
	// the hybrid exchange, so a classical one with it is a downgrade.
	pinned := requirePQ || theirs.Key.HasKEM()
	// Under the hybrid-only policy every peer must use the hybrid exchange
	// with sealed link data; only --allow-classical relaxes it.
	strict := policy.Strict()
	requirePQ = pinned || strict
	refuse := func() error {
		if pinned {
			return ErrDowngrade
		}
		return policy.ErrClassicalPeer
	}

	var ssKEM []byte
	pq, link := false, false
	if initiator {
		for _, c := range theirs.Caps {
			if !mine.offers(c) {
				return nil, theirs.Key, errors.New("peer chose a capability that was not offered")
			}
		}
		switch {
		case theirs.offers(CapHybrid):
			if len(theirs.KemCT) != mlkem.CiphertextSize768 || len(theirs.KemEK) != 0 {
				return nil, theirs.Key, errors.New("peer sent a malformed post-quantum reply")
			}
			if ssKEM, err = dk.Decapsulate(theirs.KemCT); err != nil {
				return nil, theirs.Key, err
			}
			pq, link = true, theirs.offers(CapLinkAEAD)
			if strict && !link {
				return nil, theirs.Key, errNoLinkSeal
			}
		case len(theirs.KemCT) != 0 || len(theirs.Caps) != 0:
			return nil, theirs.Key, errors.New("peer sent a malformed post-quantum reply")
		}
	} else {
		if theirs.offers(CapHybrid) {
			ek, err := mlkem.NewEncapsulationKey768(theirs.KemEK)
			if err != nil {
				return nil, theirs.Key, errors.New("peer sent a malformed post-quantum key")
			}
			if len(theirs.KemCT) != 0 {
				return nil, theirs.Key, errors.New("peer sent a malformed post-quantum offer")
			}
			var ct []byte
			ssKEM, ct = ek.Encapsulate()
			mine.Caps, mine.KemCT = []string{CapHybrid}, ct
			if theirs.offers(CapLinkAEAD) {
				mine.Caps = append(mine.Caps, CapLinkAEAD)
				link = true
			}
			pq = true
		}
		if !pq && requirePQ {
			// Refuse before answering, so nothing classical is signed. An
			// older ferry reads this hello, sees a protocol it does not
			// speak and tells its user that one side needs updating.
			if b, err := json.Marshal(hello{Proto: refusedProto}); err == nil {
				rv.WriteFrame(rw, b)
			}
			return nil, theirs.Key, refuse()
		}
		if strict && !link {
			return nil, theirs.Key, errNoLinkSeal
		}
		b, err := json.Marshal(mine)
		if err != nil {
			return nil, keys.Public{}, err
		}
		if err := rv.WriteFrame(rw, b); err != nil {
			return nil, keys.Public{}, err
		}
	}
	if !pq && requirePQ {
		return nil, theirs.Key, refuse()
	}
	ini, rsp := mine, theirs
	if !initiator {
		ini, rsp = theirs, mine
	}
	var th []byte
	label := "ferry handshake v1\x00"
	if pq {
		th = transcriptPQ(context, ini, rsp)
		label = "ferry handshake v2\x00"
	} else {
		th = transcript(context, ini, rsp)
	}
	// Round 2: each side signs the transcript with its long-term key.
	sig := ed25519.Sign(me.SignKey, append([]byte(label), th...))
	var theirSig []byte
	if err := exchange(rw, initiator, sig, &theirSig); err != nil {
		return nil, keys.Public{}, err
	}
	if !ed25519.Verify(theirs.Key.Sign, append([]byte(label), th...), theirSig) {
		return nil, theirs.Key, errors.New("peer's signature does not match its key: possible tampering")
	}
	pe, err := ecdh.X25519().NewPublicKey(theirs.Eph)
	if err != nil {
		return nil, theirs.Key, err
	}
	shared, err := eph.ECDH(pe)
	if err != nil {
		return nil, theirs.Key, err
	}
	if !pq {
		c, err := newConn(rw, shared, th, initiator)
		return c, theirs.Key, err
	}
	c, err := newHybridConn(rw, "ferry secure v2", ssKEM, shared, th, initiator, link)
	return c, theirs.Key, err
}

// newHybridConn derives every key of a hybrid session from one combiner
// input, each under its own label: the two signaling keys, the binding,
// and (with link) the two link keys, which are used nowhere else.
func newHybridConn(rw io.ReadWriter, label string, ssKEM, classical, transcript []byte, initiator, link bool) (*Conn, error) {
	ki := hybrid.Derive(transcript, label+" initiator", ssKEM, classical)
	kr := hybrid.Derive(transcript, label+" responder", ssKEM, classical)
	if !initiator {
		ki, kr = kr, ki
	}
	c, err := fromKeys(rw, ki, kr)
	if err != nil {
		return nil, err
	}
	c.Binding = hybrid.Derive(transcript, label+" binding", ssKEM, classical)
	c.PQ = true
	if link {
		li := hybrid.Derive(transcript, label+" link initiator", ssKEM, classical)
		lr := hybrid.Derive(transcript, label+" link responder", ssKEM, classical)
		if !initiator {
			li, lr = lr, li
		}
		c.linkSend, c.linkRecv = li, lr
	}
	return c, nil
}

// UpgradePQ strengthens a session made from a PAKE (FromPAKE) with an
// ephemeral ML-KEM-768 exchange run inside it: the initiator sends a fresh
// encapsulation key, the responder a ciphertext to it, and the new keys
// come from the ML-KEM secret and the old session's binding, salted with a
// hash of the PAKE transcript, the encapsulation key and the ciphertext.
// The returned Conn replaces c on the same stream. link turns on link
// sealing (CapLinkAEAD); both sides must have agreed to it beforehand, in
// a way bound into transcript.
func UpgradePQ(c *Conn, transcript []byte, initiator, link bool) (*Conn, error) {
	var ssKEM, ek, ct []byte
	if initiator {
		dk, err := mlkem.GenerateKey768()
		if err != nil {
			return nil, err
		}
		ek = dk.EncapsulationKey().Bytes()
		if err := c.Send(ek); err != nil {
			return nil, err
		}
		if ct, err = c.Recv(); err != nil {
			return nil, err
		}
		if ssKEM, err = dk.Decapsulate(ct); err != nil {
			return nil, errors.New("peer sent a malformed post-quantum reply")
		}
	} else {
		var err error
		if ek, err = c.Recv(); err != nil {
			return nil, err
		}
		k, err := mlkem.NewEncapsulationKey768(ek)
		if err != nil {
			return nil, errors.New("peer sent a malformed post-quantum key")
		}
		ssKEM, ct = k.Encapsulate()
		if err := c.Send(ct); err != nil {
			return nil, err
		}
	}
	th := hybrid.Transcript([]byte("ferry code transcript v2"), transcript, ek, ct)
	return newHybridConn(c.rw, "ferry code v2", ssKEM, c.Binding, th, initiator, link)
}

func transcript(context []byte, ini, rsp hello) []byte {
	h := sha256.New()
	put := func(b []byte) {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(b)))
		h.Write(l[:])
		h.Write(b)
	}
	put([]byte("ferry transcript v1"))
	put(context)
	for _, x := range []hello{ini, rsp} {
		put(x.Key.Sign)
		put(x.Key.Box)
		put(x.Eph)
	}
	return h.Sum(nil)
}

// transcriptPQ covers everything either side sent in round 1 that matters:
// the protocol, the offered and chosen capabilities, both identities in
// full (name, peer ID, Ed25519, X25519 and ML-KEM keys), both ephemeral X25519 keys, the ephemeral ML-KEM
// encapsulation key and the ciphertext.
func transcriptPQ(context []byte, ini, rsp hello) []byte {
	parts := [][]byte{[]byte("ferry transcript v2"), context}
	for _, x := range []hello{ini, rsp} {
		parts = append(parts,
			[]byte(x.Proto), capsBytes(x.Caps),
			[]byte(x.Key.Name), []byte(x.Key.Peer),
			x.Key.Sign, x.Key.Box, x.Key.KEM, x.Key.KEMSig,
			x.Eph, x.KemEK, x.KemCT)
	}
	return hybrid.Transcript(parts...)
}

// capsBytes encodes a capability list unambiguously: a 2-byte count, then
// each name with a 2-byte length.
func capsBytes(caps []string) []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(len(caps)))
	for _, c := range caps {
		b = binary.BigEndian.AppendUint16(b, uint16(len(c)))
		b = append(b, c...)
	}
	return b
}

func readHello(rw io.ReadWriter, h *hello) error {
	in, err := rv.ReadFrame(rw, 64<<10)
	if err != nil {
		return err
	}
	return json.Unmarshal(in, h)
}

// exchange sends mine and reads theirs; the initiator writes first.
func exchange(rw io.ReadWriter, initiator bool, mine, theirs any) error {
	b, err := json.Marshal(mine)
	if err != nil {
		return err
	}
	if initiator {
		if err := rv.WriteFrame(rw, b); err != nil {
			return err
		}
	}
	in, err := rv.ReadFrame(rw, 64<<10)
	if err != nil {
		return err
	}
	if !initiator {
		if err := rv.WriteFrame(rw, b); err != nil {
			return err
		}
	}
	return json.Unmarshal(in, theirs)
}
