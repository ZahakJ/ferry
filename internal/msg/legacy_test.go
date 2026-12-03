package msg

// Mailbox sealing exactly as ferry did it before post-quantum support
// (commit 1830ae2), kept to prove old and new read each other's envelopes.

import (
	"crypto/rand"
	"encoding/json"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/ZahakJ/ferry/internal/keys"
)

type oldEnvelope struct {
	V     int    `json:"v"`
	From  string `json:"k"`
	Nonce []byte `json:"n"`
	CT    []byte `json:"c"`
}

func oldSeal(id *keys.Identity, to keys.Public, m *Message) ([]byte, error) {
	m.Sign(id)
	plain, _ := json.Marshal(m)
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
	from := id.Public().ID()
	ad := []byte("ferry mbox v1\x00" + from + "\x00" + to.ID())
	return json.Marshal(oldEnvelope{V: 1, From: from, Nonce: nonce, CT: aead.Seal(nil, nonce, plain, ad)})
}

func oldOpen(id *keys.Identity, contacts keys.Contacts, data []byte) (*Message, keys.Contact, error) {
	var e oldEnvelope
	if err := json.Unmarshal(data, &e); err != nil || e.V != 1 {
		return nil, keys.Contact{}, ErrNotForUs
	}
	var from keys.Contact
	found := false
	for _, c := range contacts {
		if c.Key.ID() == e.From {
			from, found = c, true
		}
	}
	if !found {
		return nil, keys.Contact{}, ErrNotForUs
	}
	k, err := boxKey(id, from.Key)
	if err != nil {
		return nil, from, err
	}
	aead, err := chacha20poly1305.NewX(k)
	if err != nil {
		return nil, from, err
	}
	if len(e.Nonce) != aead.NonceSize() {
		return nil, from, ErrNotForUs
	}
	ad := []byte("ferry mbox v1\x00" + e.From + "\x00" + id.Public().ID())
	plain, err := aead.Open(nil, e.Nonce, e.CT, ad)
	if err != nil {
		return nil, from, ErrNotForUs
	}
	var m Message
	if err := json.Unmarshal(plain, &m); err != nil {
		return nil, from, err
	}
	if err := m.Verify(from.Key, id.Public()); err != nil {
		return nil, from, err
	}
	return &m, from, nil
}
