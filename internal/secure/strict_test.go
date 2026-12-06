package secure

import (
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/ZahakJ/ferry/internal/policy"
)

// Under the hybrid-only policy a new responder refuses an old initiator
// before signing anything, and the old ferry is told one side needs
// updating.
func TestStrictRefusesOldInitiator(t *testing.T) {
	a, b := ids(t)
	x, y := net.Pipe()
	errc := make(chan error, 1)
	go func() {
		_, _, err := Handshake(y, b, []byte("ctx"), false, open)
		y.Close()
		errc <- err
	}()
	_, _, oldErr := oldHandshake(x, a, []byte("ctx"), true, func(oldPublic) error { return nil })
	x.Close()
	if err := <-errc; !errors.Is(err, policy.ErrClassicalPeer) {
		t.Fatalf("responder: %v", err)
	}
	if oldErr == nil || !strings.Contains(oldErr.Error(), "one side needs updating") {
		t.Fatalf("old initiator was not told to update: %v", oldErr)
	}
}

// And a new initiator refuses an old responder.
func TestStrictRefusesOldResponder(t *testing.T) {
	a, b := ids(t)
	x, y := net.Pipe()
	go func() {
		oldHandshake(y, b, []byte("ctx"), false, func(oldPublic) error { return nil })
		y.Close()
	}()
	_, _, err := Handshake(x, a, []byte("ctx"), true, open)
	x.Close()
	if !errors.Is(err, policy.ErrClassicalPeer) {
		t.Fatalf("initiator: %v", err)
	}
}

// A peer that offers the hybrid exchange without sealed link data is
// refused under the policy, and accepted with the escape hatch.
func TestStrictRequiresLinkSealing(t *testing.T) {
	a, b := ids(t)
	old := offered
	offered = []string{CapHybrid}
	defer func() { offered = old }()
	try := func() (error, error) {
		x, y := net.Pipe()
		errc := make(chan error, 1)
		go func() {
			_, _, err := Handshake(y, b, []byte("ctx"), false, open)
			y.Close()
			errc <- err
		}()
		_, _, ea := Handshake(x, a, []byte("ctx"), true, open)
		x.Close()
		return ea, <-errc
	}
	if _, eb := try(); !errors.Is(eb, errNoLinkSeal) {
		t.Fatalf("hybrid without link sealing accepted: %v", eb)
	}
	allowClassical(t)
	if ea, eb := try(); ea != nil || eb != nil {
		t.Fatal(ea, eb)
	}
}
