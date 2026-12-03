package link_test

import (
	"context"
	"testing"

	"github.com/ZahakJ/ferry/internal/link"
	"github.com/ZahakJ/ferry/internal/linktest"
)

func TestLink(t *testing.T) {
	a, b := linktest.Pair(t, link.Options{Lanes: 4})
	if len(a.Lanes) != 4 || len(b.Lanes) != 4 {
		t.Fatalf("lanes %d %d", len(a.Lanes), len(b.Lanes))
	}
	if a.Path != "direct" {
		t.Errorf("path %q", a.Path)
	}
	if err := a.SendCtl(map[string]string{"hi": "there"}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := b.Ctl.Read(buf)
	if err != nil || string(buf[:n]) != `{"hi":"there"}` {
		t.Fatal(string(buf[:n]), err)
	}
	ctx := context.Background()
	msg := make([]byte, link.MaxMessage)
	for i, ln := range a.Lanes {
		msg[0] = byte(i)
		if err := ln.Write(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	for i, ln := range b.Lanes {
		big := make([]byte, link.MaxMessage)
		n, err := ln.RW.Read(big)
		if err != nil || n != link.MaxMessage || big[0] != byte(i) {
			t.Fatal(i, n, err)
		}
	}
}

func TestLinkSealedAndClassical(t *testing.T) {
	a, b := linktest.Pair(t, link.Options{Lanes: 2})
	if !a.Sealed || !b.Sealed {
		t.Fatal("link between current peers is not sealed")
	}
	c, d := linktest.PairClassical(t, link.Options{Lanes: 2})
	if c.Sealed || d.Sealed {
		t.Fatal("classical link claims sealing")
	}
	// The classical link (an older peer) still carries data.
	if err := c.SendCtl("hi"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	if n, err := d.Ctl.Read(buf); err != nil || string(buf[:n]) != `"hi"` {
		t.Fatal(string(buf[:n]), err)
	}
}

// Many full-size frames across all lanes, every one checked.
func TestLinkSealedLargeTransfer(t *testing.T) {
	a, b := linktest.Pair(t, link.Options{Lanes: 4})
	const perLane = 24 // 4 lanes x 24 x 1 MiB = 96 MiB
	ctx := context.Background()
	errc := make(chan error, len(a.Lanes))
	for i, ln := range a.Lanes {
		go func() {
			msg := make([]byte, link.MaxMessage)
			for k := range perLane {
				msg[0], msg[1], msg[len(msg)-1] = byte(i), byte(k), byte(k^i)
				if err := ln.Write(ctx, msg); err != nil {
					errc <- err
					return
				}
			}
			errc <- nil
		}()
	}
	for i, ln := range b.Lanes {
		seen := map[byte]bool{}
		buf := make([]byte, link.MaxMessage)
		for range perLane {
			n, err := ln.RW.Read(buf)
			if err != nil || n != link.MaxMessage || buf[0] != byte(i) || buf[len(buf)-1] != buf[1]^byte(i) || seen[buf[1]] {
				t.Fatal(i, n, err)
			}
			seen[buf[1]] = true
		}
	}
	for range a.Lanes {
		if err := <-errc; err != nil {
			t.Fatal(err)
		}
	}
}
