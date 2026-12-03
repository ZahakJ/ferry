package pair

import (
	"errors"
	"io"
	"net"
	"testing"
)

func run2(t *testing.T, a, b Code) (ra, rb *Result, ea, eb error) {
	t.Helper()
	x, y := net.Pipe()
	done := make(chan struct{})
	go func() {
		rb, eb = Run(y, b, "pair", []byte("bind"), false)
		if eb != nil {
			y.Close()
		}
		close(done)
	}()
	ra, ea = Run(x, a, "pair", []byte("bind"), true)
	if ea != nil {
		x.Close()
	}
	<-done
	return
}

func TestPairing(t *testing.T) {
	c := NewCode()
	ra, rb, ea, eb := run2(t, c, c)
	if ea != nil || eb != nil {
		t.Fatal(ea, eb)
	}
	if ra.SAS != rb.SAS {
		t.Fatalf("SAS differ: %q %q", ra.SAS, rb.SAS)
	}
	go ra.Conn.Send([]byte("hi"))
	m, err := rb.Conn.Recv()
	if err != nil || string(m) != "hi" {
		t.Fatal(m, err)
	}
}

func TestWrongCode(t *testing.T) {
	a := NewCode()
	b := a
	b.Words = append([]string{}, a.Words...)
	b.Words[2] = "zebra"
	if a.Words[2] == "zebra" {
		b.Words[2] = "acorn"
	}
	_, _, ea, eb := run2(t, a, b)
	if !errors.Is(ea, ErrWrongCode) || !errors.Is(eb, ErrWrongCode) {
		t.Fatalf("want wrong-code on both sides, got %v / %v", ea, eb)
	}
}

func TestParse(t *testing.T) {
	c, err := Parse(" 7 Acorn-tulip  otter ")
	if err != nil || c.String() != "7-acorn-tulip-otter" {
		t.Fatal(c, err)
	}
	if _, err := Parse("7-acron-tulip-otter"); err == nil || err.Error() != `"acron" is not a code word; did you mean "acorn"?` {
		t.Fatal(err)
	}
	if _, err := Parse("acorn-tulip-otter"); err == nil {
		t.Fatal("want error")
	}
}

func runPQ(t *testing.T, pqA, pqB bool) (ra, rb *Result, ea, eb error) {
	t.Helper()
	pick := func(pq bool) func(io.ReadWriter, Code, string, []byte, bool) (*Result, error) {
		if pq {
			return func(rw io.ReadWriter, c Code, p string, b []byte, j bool) (*Result, error) {
				return RunPQ(rw, c, p, b, j, true)
			}
		}
		return Run
	}
	c := NewCode()
	x, y := net.Pipe()
	done := make(chan struct{})
	go func() {
		rb, eb = pick(pqB)(y, c, "pair", []byte("bind"), false)
		if eb != nil {
			y.Close()
		}
		close(done)
	}()
	ra, ea = pick(pqA)(x, c, "pair", []byte("bind"), true)
	if ea != nil {
		x.Close()
	}
	<-done
	return
}

func TestPairingPQ(t *testing.T) {
	ra, rb, ea, eb := runPQ(t, true, true)
	if ea != nil || eb != nil {
		t.Fatal(ea, eb)
	}
	if !ra.Conn.PQ || !rb.Conn.PQ || ra.SAS != rb.SAS {
		t.Fatal("post-quantum code session not established")
	}
	as, ar, ok1 := ra.Conn.LinkKeys()
	bs, br, ok2 := rb.Conn.LinkKeys()
	if !ok1 || !ok2 || string(as) != string(br) || string(ar) != string(bs) || string(as) == string(ar) {
		t.Fatal("link keys missing or not per direction")
	}
	go ra.Conn.Send([]byte("hi"))
	if m, err := rb.Conn.Recv(); err != nil || string(m) != "hi" {
		t.Fatal(m, err)
	}
}

// If someone hides the agreement from one side, the code fails closed.
func TestPairingPQMismatchFailsClosed(t *testing.T) {
	for _, sides := range [][2]bool{{true, false}, {false, true}} {
		_, _, ea, eb := runPQ(t, sides[0], sides[1])
		if !errors.Is(ea, ErrWrongCode) || !errors.Is(eb, ErrWrongCode) {
			t.Fatalf("%v: want wrong-code on both sides, got %v / %v", sides, ea, eb)
		}
	}
}
