package pipe

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"testing"
	"time"

	"github.com/ZahakJ/ferry/internal/link"
	"github.com/ZahakJ/ferry/internal/linktest"
)

// A byte stream (the ssh ProxyCommand path) crosses a sealed link intact.
func TestPumpSealed(t *testing.T) {
	a, b := linktest.Pair(t, link.Options{Lanes: 1})
	if !a.Sealed {
		t.Fatal("not sealed")
	}
	data := make([]byte, 3<<20)
	rand.Read(data)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		_, _, err := Pump(ctx, b, bytes.NewReader(nil), &out, nil)
		done <- err
	}()
	if _, _, err := Pump(ctx, a, bytes.NewReader(data), io.Discard, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || !bytes.Equal(out.Bytes(), data) {
		t.Fatal("stream damaged", err, out.Len())
	}
}
