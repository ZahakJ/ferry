package secure

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/policy"
	"github.com/ZahakJ/ferry/internal/rv"
)

func ids(t *testing.T) (*keys.Identity, *keys.Identity) {
	t.Helper()
	a, err := keys.New("a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := keys.New("b")
	if err != nil {
		t.Fatal(err)
	}
	return a, b
}

func pinned(keys.Public) (bool, error) { return true, nil }

// ---- old and new ----

func TestOldInitiatorNewResponder(t *testing.T) {
	allowClassical(t)
	a, b := ids(t)
	x, y := net.Pipe()
	var cb *Conn
	var eb error
	done := make(chan struct{})
	go func() {
		defer close(done)
		cb, _, eb = Handshake(y, b, []byte("ctx"), false, open)
	}()
	ca, _, ea := oldHandshake(x, a, []byte("ctx"), true, func(oldPublic) error { return nil })
	<-done
	if ea != nil || eb != nil {
		t.Fatal(ea, eb)
	}
	if cb.PQ {
		t.Fatal("classical session reported as post-quantum")
	}
	talk(t, ca, cb)
	talk(t, cb, ca)
}

func TestNewInitiatorOldResponder(t *testing.T) {
	allowClassical(t)
	a, b := ids(t)
	x, y := net.Pipe()
	var cb *Conn
	var eb error
	done := make(chan struct{})
	go func() {
		defer close(done)
		cb, _, eb = oldHandshake(y, b, []byte("ctx"), false, func(oldPublic) error { return nil })
	}()
	ca, _, ea := Handshake(x, a, []byte("ctx"), true, open)
	<-done
	if ea != nil || eb != nil {
		t.Fatal(ea, eb)
	}
	if ca.PQ {
		t.Fatal("classical session reported as post-quantum")
	}
	talk(t, ca, cb)
}

// A peer pinned to post-quantum exchange is refused if it shows up old.
func TestPinnedRefusesOldPeer(t *testing.T) {
	a, b := ids(t)
	// New responder, pinned, old initiator.
	x, y := net.Pipe()
	errc := make(chan error, 1)
	go func() {
		_, _, err := Handshake(y, b, []byte("ctx"), false, pinned)
		y.Close()
		errc <- err
	}()
	oldHandshake(x, a, []byte("ctx"), true, func(oldPublic) error { return nil })
	x.Close()
	if err := <-errc; !errors.Is(err, ErrDowngrade) {
		t.Fatalf("responder: %v", err)
	}
	// New initiator, pinned, old responder.
	x, y = net.Pipe()
	go func() {
		oldHandshake(y, b, []byte("ctx"), false, func(oldPublic) error { return nil })
		y.Close()
	}()
	_, _, err := Handshake(x, a, []byte("ctx"), true, pinned)
	x.Close()
	if !errors.Is(err, ErrDowngrade) {
		t.Fatalf("initiator: %v", err)
	}
}

// ---- a man in the middle ----

// mitm relays frames between the two sides; edit may rewrite each one.
// n counts frames per direction.
func mitm(edit func(fromInitiator bool, n int, frame []byte) []byte) (ini, rsp net.Conn) {
	ini, p1 := net.Pipe()
	p2, rsp := net.Pipe()
	relay := func(from, to net.Conn, dir bool) {
		for n := 0; ; n++ {
			f, err := rv.ReadFrame(from, 1<<20)
			if err == nil {
				err = rv.WriteFrame(to, edit(dir, n, f))
			}
			if err != nil {
				from.Close()
				to.Close()
				return
			}
		}
	}
	go relay(p1, p2, true)
	go relay(p2, p1, false)
	return ini, rsp
}

func editHello(f []byte, change func(*hello)) []byte {
	var h hello
	if json.Unmarshal(f, &h) != nil {
		return f
	}
	change(&h)
	b, _ := json.Marshal(h)
	return b
}

type outcome struct {
	ca, cb *Conn
	ea, eb error
}

func run(t *testing.T, edit func(bool, int, []byte) []byte, acceptA, acceptB func(keys.Public) (bool, error)) outcome {
	t.Helper()
	a, b := ids(t)
	x, y := mitm(edit)
	var o outcome
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.cb, _, o.eb = Handshake(y, b, []byte("ctx"), false, acceptB)
		if o.eb != nil {
			y.Close()
		}
	}()
	o.ca, _, o.ea = Handshake(x, a, []byte("ctx"), true, acceptA)
	if o.ea != nil {
		x.Close()
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("handshake hung")
	}
	return o
}

// failedClosed reports whether the attack left no working session: a
// handshake error on some side, or keys that do not agree.
func (o outcome) failedClosed() bool {
	if o.ea != nil || o.eb != nil {
		return true
	}
	go o.ca.Send([]byte("x"))
	_, err := o.cb.Recv()
	return err != nil
}

func strip(h *hello) { h.Caps, h.KemEK, h.KemCT = nil, nil, nil }

func stripAll(h *hello) { strip(h); h.Key = h.Key.Classical() }

// Removing the post-quantum offer between two current peers must not
// yield a classical session: each advertises a signed ML-KEM key, so the
// other demands the hybrid exchange.
func TestStripOfferFailsClosed(t *testing.T) {
	o := run(t, func(fromIni bool, n int, f []byte) []byte {
		if fromIni && n == 0 {
			return editHello(f, strip)
		}
		return f
	}, open, open)
	if !errors.Is(o.eb, ErrDowngrade) {
		t.Fatalf("responder accepted a stripped offer: %v / %v", o.ea, o.eb)
	}
}

// Stripping the offer and the initiator's ML-KEM key still fails: the
// responder's own hello shows its signed key, so the initiator refuses.
func TestStripOfferAndKeyFailsClosed(t *testing.T) {
	edit := func(fromIni bool, n int, f []byte) []byte {
		if fromIni && n == 0 {
			return editHello(f, stripAll)
		}
		return f
	}
	// Hybrid-only: the responder sees an old-looking initiator and refuses.
	o := run(t, edit, open, open)
	if !errors.Is(o.eb, policy.ErrClassicalPeer) || !o.failedClosed() {
		t.Fatalf("stripped handshake went through: %v / %v", o.ea, o.eb)
	}
	// With classical allowed, the responder's signed key still gives it away.
	allowClassical(t)
	o = run(t, edit, open, open)
	if !errors.Is(o.ea, ErrDowngrade) || !o.failedClosed() {
		t.Fatalf("stripped handshake went through: %v / %v", o.ea, o.eb)
	}
}

// Stripping the reply's post-quantum part fails too.
func TestStripReplyFailsClosed(t *testing.T) {
	for _, change := range []func(*hello){strip, stripAll} {
		o := run(t, func(fromIni bool, n int, f []byte) []byte {
			if !fromIni && n == 0 {
				return editHello(f, change)
			}
			return f
		}, open, open)
		if !o.failedClosed() {
			t.Fatal("stripped reply went through")
		}
	}
}

// Stripping everything in both directions looks exactly like two old
// ferries. Under the hybrid-only policy that fails closed even between
// unpinned peers. With classical allowed it succeeds (classical, and
// reported as such) unless either side has pinned the other.
func TestStripEverything(t *testing.T) {
	edit := func(fromIni bool, n int, f []byte) []byte {
		if n == 0 {
			return editHello(f, stripAll)
		}
		return f
	}
	o := run(t, edit, open, open)
	if !o.failedClosed() || !errors.Is(o.eb, policy.ErrClassicalPeer) {
		t.Fatalf("hybrid-only, unpinned: %v / %v", o.ea, o.eb)
	}
	allowClassical(t)
	o = run(t, edit, open, open)
	if o.ea != nil || o.eb != nil || o.ca.PQ || o.cb.PQ {
		t.Fatalf("unpinned: %v %v", o.ea, o.eb)
	}
	for _, accepts := range [][2]func(keys.Public) (bool, error){{pinned, open}, {open, pinned}} {
		o := run(t, edit, accepts[0], accepts[1])
		if !o.failedClosed() {
			t.Fatal("pinned peer accepted a fully stripped handshake")
		}
		if !errors.Is(o.ea, ErrDowngrade) && !errors.Is(o.eb, ErrDowngrade) {
			t.Fatalf("not reported as a downgrade: %v / %v", o.ea, o.eb)
		}
	}
}

// Every field of either hello, and either signature, altered in flight,
// must break the handshake.
func TestTamperEveryField(t *testing.T) {
	flip := func(b []byte) []byte {
		c := bytes.Clone(b)
		if len(c) == 0 {
			return []byte{1}
		}
		c[len(c)/2] ^= 0x40
		return c
	}
	other, _ := keys.New("mallory")
	fields := map[string]func(*hello){
		"proto":    func(h *hello) { h.Proto = "ferry/2" },
		"name":     func(h *hello) { h.Key.Name = "mallory" },
		"sign":     func(h *hello) { h.Key.Sign = flip(h.Key.Sign) },
		"box":      func(h *hello) { h.Key.Box = flip(h.Key.Box) },
		"box-swap": func(h *hello) { h.Key.Box = other.Public().Box },
		"kem":      func(h *hello) { h.Key.KEM = flip(h.Key.KEM) },
		"kem-swap": func(h *hello) { h.Key.KEM, h.Key.KEMSig = other.Public().KEM, other.Public().KEMSig },
		"kem-sig":  func(h *hello) { h.Key.KEMSig = flip(h.Key.KEMSig) },
		"eph":      func(h *hello) { h.Eph = flip(h.Eph) },
		"caps":     func(h *hello) { h.Caps = []string{"x25519/0"} },
		"caps-add": func(h *hello) { h.Caps = append(h.Caps, "extra") },
		"kem-ek":   func(h *hello) { h.KemEK = flip(h.KemEK) },
		"kem-ct":   func(h *hello) { h.KemCT = flip(h.KemCT) },
	}
	for name, change := range fields {
		for _, side := range []bool{true, false} {
			o := run(t, func(fromIni bool, n int, f []byte) []byte {
				if fromIni == side && n == 0 {
					return editHello(f, change)
				}
				return f
			}, open, open)
			if !o.failedClosed() {
				t.Errorf("%s altered (from initiator %v): handshake still worked", name, side)
			}
		}
	}
	for _, side := range []bool{true, false} {
		o := run(t, func(fromIni bool, n int, f []byte) []byte {
			if fromIni == side && n == 1 {
				var sig []byte
				json.Unmarshal(f, &sig)
				b, _ := json.Marshal(flip(sig))
				return b
			}
			return f
		}, open, open)
		if !o.failedClosed() {
			t.Errorf("signature altered (from initiator %v): handshake still worked", side)
		}
	}
}

// The returned peer key carries its verified ML-KEM key, for pinning.
func TestPeerKeyCarriesKEM(t *testing.T) {
	a, b := ids(t)
	x, y := net.Pipe()
	var pb keys.Public
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, pb, _ = Handshake(y, b, []byte("ctx"), false, open)
	}()
	_, pa, err := Handshake(x, a, []byte("ctx"), true, open)
	<-done
	if err != nil || !bytes.Equal(pa.KEM, b.Public().KEM) || !bytes.Equal(pb.KEM, a.Public().KEM) {
		t.Fatal("peer ML-KEM keys not returned", err)
	}
}

// Link sealing is agreed in the signed transcript: both current peers get
// matching per-direction keys, an older peer gets none, and removing the
// capability from either hello breaks the handshake.
func TestLinkCapability(t *testing.T) {
	o := run(t, func(_ bool, _ int, f []byte) []byte { return f }, open, open)
	as, ar, ok1 := o.ca.LinkKeys()
	bs, br, ok2 := o.cb.LinkKeys()
	if o.ea != nil || o.eb != nil || !ok1 || !ok2 || !bytes.Equal(as, br) || !bytes.Equal(ar, bs) || bytes.Equal(as, ar) {
		t.Fatal("link keys not agreed", o.ea, o.eb)
	}
	for _, k := range [][]byte{as, ar} {
		if bytes.Equal(k, o.ca.Binding) {
			t.Fatal("link key reuses the binding")
		}
	}
	dropLink := func(h *hello) {
		var c []string
		for _, x := range h.Caps {
			if x != CapLinkAEAD {
				c = append(c, x)
			}
		}
		h.Caps = c
	}
	for _, side := range []bool{true, false} {
		o := run(t, func(fromIni bool, n int, f []byte) []byte {
			if fromIni == side && n == 0 {
				return editHello(f, dropLink)
			}
			return f
		}, open, open)
		if !o.failedClosed() {
			t.Errorf("link capability stripped (from initiator %v): handshake still worked", side)
		}
	}
	allowClassical(t)
	a, b := ids(t)
	x, y := net.Pipe()
	go oldHandshake(y, b, []byte("ctx"), false, func(oldPublic) error { return nil })
	c, _, err := Handshake(x, a, []byte("ctx"), true, open)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := c.LinkKeys(); ok {
		t.Fatal("link keys with an older peer")
	}
}
