package secure_test

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/link"
	"github.com/ZahakJ/ferry/internal/policy"
	"github.com/ZahakJ/ferry/internal/secure"
)

func hybridPair(t *testing.T) (*secure.Conn, *secure.Conn) {
	t.Helper()
	a, _ := keys.New("a")
	b, _ := keys.New("b")
	x, y := net.Pipe()
	ok := func(keys.Public) (bool, error) { return false, nil }
	var cb *secure.Conn
	var eb error
	done := make(chan struct{})
	go func() { defer close(done); cb, _, eb = secure.Handshake(y, b, []byte("c"), false, ok) }()
	ca, _, ea := secure.Handshake(x, a, []byte("c"), true, ok)
	<-done
	if ea != nil || eb != nil || !ca.PQ || !cb.PQ {
		t.Fatal(ea, eb)
	}
	return ca, cb
}

// Link keys are handed out once, so a second link on one session cannot
// reuse AES-GCM nonces: it is refused.
func TestLinkKeysOneShot(t *testing.T) {
	ca, _ := hybridPair(t)
	if _, _, ok := ca.LinkKeys(); !ok {
		t.Fatal("no link keys")
	}
	if _, _, ok := ca.LinkKeys(); ok {
		t.Fatal("link keys handed out twice")
	}
	if _, err := link.Open(context.Background(), ca, true, link.Options{}); !errors.Is(err, link.ErrUnsealed) {
		t.Fatal("second link opened:", err)
	}
}

// A peer that offers the hybrid exchange but not link sealing is refused
// at the handshake (see TestStrictRequiresLinkSealing). With classical
// allowed it gets a post-quantum session, but still no link: file data
// would travel under DTLS alone while the session reports post-quantum.
func TestHybridWithoutLinkSealingRefused(t *testing.T) {
	policy.SetAllowClassical(true)
	defer policy.SetAllowClassical(false)
	restore := secure.SetOffered([]string{secure.CapHybrid})
	ca, cb := hybridPair(t)
	restore()
	for _, c := range []*secure.Conn{ca, cb} {
		if _, err := link.Open(context.Background(), c, true, link.Options{}); !errors.Is(err, link.ErrUnsealed) {
			t.Fatal("unsealed link under a post-quantum session:", err)
		}
	}
}
