package session

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/policy"
	"github.com/ZahakJ/ferry/internal/secure"
)

type introduction struct {
	// Key carries the ML-KEM key and its self-signature when this side
	// has one; an older ferry ignores those fields.
	Key keys.Public `json:"key"`
	// Sig proves the sender holds Key: it signs this session's binding
	// and the key itself, so a key copied from someone else cannot be
	// presented as one's own. It covers Key.Classical(), which is what an
	// older ferry decodes and checks; the ML-KEM key is bound to the same
	// identity by Key.KEMSig.
	Sig []byte `json:"sig"`
}

func introBytes(binding []byte, k keys.Public) []byte {
	b, _ := json.Marshal(k.Classical())
	return append(append([]byte("ferry introduce v1\x00"), binding...), b...)
}

// Introduce swaps long-term identities over a fresh code session and
// returns the peer's. Both messages travel sealed under the code's key, so
// only someone who knew the words could have sent them.
func Introduce(s *Session, me *keys.Identity) (keys.Public, error) {
	pub := me.Public()
	mine := introduction{Key: pub, Sig: ed25519.Sign(me.SignKey, introBytes(s.Conn.Binding, pub))}
	errc := make(chan error, 1)
	go func() { errc <- s.Conn.SendJSON(mine) }()
	var in introduction
	if err := s.Conn.RecvJSON(&in); err != nil {
		return keys.Public{}, err
	}
	if err := <-errc; err != nil {
		return keys.Public{}, err
	}
	if len(in.Key.Sign) != ed25519.PublicKeySize || len(in.Key.Box) != 32 || in.Key.Peer == "" {
		return keys.Public{}, errors.New("the other side sent an incomplete identity")
	}
	if !ed25519.Verify(in.Key.Sign, introBytes(s.Conn.Binding, in.Key), in.Sig) {
		return keys.Public{}, errors.New("the other side could not prove it holds the key it sent")
	}
	if err := in.Key.VerifyKEM(); err != nil {
		return keys.Public{}, fmt.Errorf("the other side sent a bad post-quantum key: %w", err)
	}
	if string(in.Key.Sign) == string(pub.Sign) {
		return keys.Public{}, errors.New("that is this machine's own code")
	}
	if policy.Strict() && !in.Key.HasKEM() {
		return keys.Public{}, policy.ErrClassicalPeer
	}
	return in.Key, nil
}

// Remember stores a newly paired peer under name (or a free variant of
// it) and returns the name used. Pairing again with the same machine
// updates its entry.
func Remember(name string, k keys.Public) (string, error) {
	var n string
	err := keys.UpdateContacts(func(cs keys.Contacts) error {
		var err error
		n, err = remember(cs, name, k)
		return err
	})
	return n, err
}

func remember(cs keys.Contacts, name string, k keys.Public) (string, error) {
	c := keys.Contact{Key: k, Paired: time.Now().UTC()}
	if k.HasKEM() {
		c.PQSince = c.Paired
	}
	if old, ok := cs.ByKey(k.Sign); ok {
		if old.PQ() && !k.HasKEM() {
			return "", fmt.Errorf("%w: %s used post-quantum keys before, but this pairing offers none (an older ferry on that machine?). Refusing; if this is intended, run `ferry forget %s` first", secure.ErrDowngrade, old.Name, old.Name)
		}
		if old.PQ() && string(old.Key.KEM) == string(k.KEM) {
			c.PQSince = old.PQSince
		}
		delete(cs, old.Name)
	}
	if policy.Strict() && !k.HasKEM() {
		return "", policy.ErrClassicalPeer
	}
	n := cs.FreeName(name, k)
	c.Name = n
	cs[n] = c
	return n, nil
}
