package secure

// The contact handshake exactly as ferry spoke it before post-quantum
// support (commit 1830ae2), kept to prove that old and new interoperate.
// oldPublic is the identity type of that version: it has no ML-KEM
// fields, so what an old peer decodes and re-encodes is what it saw.

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/ZahakJ/ferry/internal/keys"
)

type oldPublic struct {
	Name string `json:"name"`
	Sign []byte `json:"sign"`
	Box  []byte `json:"box"`
	Peer string `json:"peer,omitempty"`
}

type oldHello struct {
	Proto string    `json:"proto"`
	Key   oldPublic `json:"key"`
	Eph   []byte    `json:"eph"`
	Sig   []byte    `json:"sig,omitempty"`
}

func oldPub(id *keys.Identity) oldPublic {
	p := id.Public()
	return oldPublic{Name: p.Name, Sign: p.Sign, Box: p.Box, Peer: p.Peer}
}

func oldHandshake(rw io.ReadWriter, me *keys.Identity, context []byte, initiator bool,
	accept func(oldPublic) error) (*Conn, oldPublic, error) {

	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, oldPublic{}, err
	}
	mine := oldHello{Proto: "ferry/1", Key: oldPub(me), Eph: eph.PublicKey().Bytes()}
	var theirs oldHello
	if err := exchange(rw, initiator, mine, &theirs); err != nil {
		return nil, oldPublic{}, err
	}
	if theirs.Proto != "ferry/1" {
		return nil, oldPublic{}, fmt.Errorf("peer speaks %q, not ferry/1: one side needs updating", theirs.Proto)
	}
	if len(theirs.Key.Sign) != ed25519.PublicKeySize {
		return nil, oldPublic{}, errors.New("peer sent a malformed key")
	}
	if err := accept(theirs.Key); err != nil {
		return nil, theirs.Key, err
	}
	ini, rsp := mine, theirs
	if !initiator {
		ini, rsp = theirs, mine
	}
	th := oldTranscript(context, ini, rsp)
	sig := ed25519.Sign(me.SignKey, append([]byte("ferry handshake v1\x00"), th...))
	var theirSig []byte
	if err := exchange(rw, initiator, sig, &theirSig); err != nil {
		return nil, oldPublic{}, err
	}
	if !ed25519.Verify(theirs.Key.Sign, append([]byte("ferry handshake v1\x00"), th...), theirSig) {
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
	c, err := newConn(rw, shared, th, initiator)
	return c, theirs.Key, err
}

func oldTranscript(context []byte, ini, rsp oldHello) []byte {
	h := sha256.New()
	put := func(b []byte) {
		var l [4]byte
		binary.BigEndian.PutUint32(l[:], uint32(len(b)))
		h.Write(l[:])
		h.Write(b)
	}
	put([]byte("ferry transcript v1"))
	put(context)
	for _, x := range []oldHello{ini, rsp} {
		put(x.Key.Sign)
		put(x.Key.Box)
		put(x.Eph)
	}
	return h.Sum(nil)
}
