package link

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"testing"
)

// wire is a message-preserving fake data channel. Written frames are
// collected; reads come from what the test queues.
type wire struct {
	sent   [][]byte
	queue  [][]byte
	closed bool
}

func (w *wire) Write(p []byte) (int, error) { return w.WriteDataChannel(p, false) }
func (w *wire) WriteDataChannel(p []byte, _ bool) (int, error) {
	w.sent = append(w.sent, bytes.Clone(p))
	return len(p), nil
}
func (w *wire) Read(p []byte) (int, error) { n, _, err := w.ReadDataChannel(p); return n, err }
func (w *wire) ReadDataChannel(p []byte) (int, bool, error) {
	if len(w.queue) == 0 {
		return 0, false, io.EOF
	}
	f := w.queue[0]
	w.queue = w.queue[1:]
	return copy(p, f), false, nil
}
func (w *wire) Close() error { w.closed = true; return nil }

func testKey(label string) []byte {
	h := sha256.Sum256([]byte("ferry link test " + label))
	return h[:]
}

// ends returns a sender on channel ch and a receiver for it.
func ends(t *testing.T, ch uint32, ordered bool) (tx *sealedRW, txw *wire, rx *sealedRW, rxw *wire) {
	t.Helper()
	a2b, b2a := testKey("a2b"), testKey("b2a")
	txw, rxw = &wire{}, &wire{}
	tx, err := seal(txw, ch, ordered, a2b, b2a)
	if err != nil {
		t.Fatal(err)
	}
	rx, err = seal(rxw, ch, ordered, b2a, a2b)
	if err != nil {
		t.Fatal(err)
	}
	return
}

func recv(rx *sealedRW) ([]byte, error) {
	buf := make([]byte, MaxMessage)
	n, err := rx.Read(buf)
	return buf[:n], err
}

func TestSealRoundTrip(t *testing.T) {
	for _, ordered := range []bool{true, false} {
		tx, txw, rx, rxw := ends(t, 3, ordered)
		msgs := [][]byte{[]byte("one"), {}, bytes.Repeat([]byte{7}, MaxMessage)}
		for _, m := range msgs {
			if _, err := tx.Write(m); err != nil {
				t.Fatal(err)
			}
		}
		for i, f := range txw.sent {
			if len(f) != len(msgs[i])+Overhead {
				t.Fatalf("frame %d is %d bytes", i, len(f))
			}
			if len(msgs[i]) > 8 && bytes.Contains(f, msgs[i][:8]) {
				t.Fatal("plaintext visible on the wire")
			}
		}
		rxw.queue = txw.sent
		for _, m := range msgs {
			got, err := recv(rx)
			if err != nil || !bytes.Equal(got, m) {
				t.Fatalf("ordered %v: %v", ordered, err)
			}
		}
	}
}

func frames(t *testing.T, ordered bool, n int) (*sealedRW, *wire, [][]byte) {
	tx, txw, rx, rxw := ends(t, 1, ordered)
	for i := 0; i < n; i++ {
		tx.Write([]byte{byte(i), 'x', 'y', 'z'})
	}
	return rx, rxw, txw.sent
}

func mustFail(t *testing.T, name string, rx *sealedRW, rxw *wire, queue ...[]byte) {
	t.Helper()
	rxw.queue = queue
	for range queue {
		if _, err := recv(rx); err != nil {
			if !errors.Is(err, ErrSealed) {
				t.Fatalf("%s: %v", name, err)
			}
			if !rxw.closed {
				t.Fatalf("%s: channel left open", name)
			}
			if _, err := recv(rx); !errors.Is(err, ErrSealed) {
				t.Fatalf("%s: channel usable after a failure", name)
			}
			return
		}
	}
	t.Fatalf("%s: accepted", name)
}

func flip(f []byte, i int) []byte { g := bytes.Clone(f); g[i] ^= 1; return g }

func TestSealTamperEveryField(t *testing.T) {
	for _, ordered := range []bool{true, false} {
		_, _, fs := frames(t, ordered, 1)
		f := fs[0]
		for name, bad := range map[string][]byte{
			"seq":        flip(f, 7),
			"ciphertext": flip(f, seqLen),
			"tag":        flip(f, len(f)-1),
			"truncated":  f[:len(f)-1],
			"too short":  f[:Overhead-1],
			"empty":      {},
			"extended":   append(bytes.Clone(f), 0),
		} {
			rx, rxw, _ := frames(t, ordered, 0)
			mustFail(t, name, rx, rxw, bad)
		}
	}
}

func TestSealOrderedRejectsReorderReplayDrop(t *testing.T) {
	_, _, fs := frames(t, true, 3)
	rx, rxw, _ := frames(t, true, 0)
	mustFail(t, "reorder", rx, rxw, fs[1], fs[0])
	rx, rxw, _ = frames(t, true, 0)
	mustFail(t, "replay", rx, rxw, fs[0], fs[0])
	rx, rxw, _ = frames(t, true, 0)
	mustFail(t, "drop", rx, rxw, fs[0], fs[2])
}

func TestSealLaneWindow(t *testing.T) {
	_, _, fs := frames(t, false, 5)
	// Reordering is normal on a lane.
	rx, rxw, _ := frames(t, false, 0)
	rxw.queue = [][]byte{fs[2], fs[0], fs[4], fs[1], fs[3]}
	for range 5 {
		if _, err := recv(rx); err != nil {
			t.Fatal("reordered lane frame refused:", err)
		}
	}
	// A replay is not.
	rxw.queue = [][]byte{fs[1]}
	if _, err := recv(rx); !errors.Is(err, ErrSealed) {
		t.Fatal("lane replay accepted:", err)
	}
	rx, rxw, _ = frames(t, false, 0)
	mustFail(t, "replay newest", rx, rxw, fs[4], fs[4])
}

func TestSealLaneWindowSlides(t *testing.T) {
	tx, txw, rx, rxw := ends(t, 1, false)
	for range window + 2 {
		tx.Write([]byte("p"))
	}
	fs := txw.sent
	rxw.queue = [][]byte{fs[0], fs[window+1]}
	for range 2 {
		if _, err := recv(rx); err != nil {
			t.Fatal(err)
		}
	}
	// fs[1] is now more than a window behind: dropped, not delivered,
	// and the lane carries on.
	rxw.queue = [][]byte{fs[1], fs[window]}
	got, err := recv(rx)
	if err != nil || rx.Stale != 1 || !bytes.Equal(got, []byte("p")) || len(rxw.queue) != 0 {
		t.Fatal("stale frame not dropped:", err, rx.Stale)
	}
	// A forged frame with a stale sequence number still kills the lane.
	mustFail(t, "forged stale", rx, rxw, flip(fs[2], len(fs[2])-1))
	// Within the window, never-seen frames are still accepted once.
	rx2 := func() *sealedRW { _, _, r, w := ends(t, 1, false); rxw = w; return r }()
	rxw.queue = [][]byte{fs[window+1], fs[3], fs[3]}
	if _, err := recv(rx2); err != nil {
		t.Fatal(err)
	}
	if _, err := recv(rx2); err != nil {
		t.Fatal("in-window frame refused:", err)
	}
	if _, err := recv(rx2); !errors.Is(err, ErrSealed) {
		t.Fatal("in-window replay accepted")
	}
}

// A frame from another channel, or our own frame reflected back, fails.
func TestSealBindsChannelAndDirection(t *testing.T) {
	a, aw, _, _ := ends(t, 1, true)
	a.Write([]byte("hello"))
	_, _, other, ow := ends(t, 2, true)
	mustFail(t, "other channel", other, ow, aw.sent[0])
	// Reflection: the sender's own receiving side (same keys, swapped).
	refl, err := seal(&wire{}, 1, true, testKey("a2b"), testKey("b2a"))
	if err != nil {
		t.Fatal(err)
	}
	rw := refl.rw.(*wire)
	mustFail(t, "reflected", refl, rw, aw.sent[0])
}

func TestSealStopsBeforeWrap(t *testing.T) {
	tx, _, _, _ := ends(t, 1, true)
	tx.wseq = maxSeq
	if _, err := tx.Write([]byte("x")); !errors.Is(err, ErrExhausted) {
		t.Fatal(err)
	}
	_, _, rx, rxw := ends(t, 1, false)
	f := make([]byte, Overhead)
	for i := range 8 {
		f[i] = 0xff
	}
	mustFail(t, "seq past the limit", rx, rxw, f)
}

func TestSealShortBuffer(t *testing.T) {
	tx, txw, rx, rxw := ends(t, 1, true)
	tx.Write([]byte("hello"))
	rxw.queue = txw.sent
	if _, err := rx.Read(make([]byte, 2)); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatal(err)
	}
}
