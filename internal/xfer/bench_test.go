package xfer

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/ZahakJ/ferry/internal/link"
	"github.com/ZahakJ/ferry/internal/linktest"
)

func cpuTime() time.Duration {
	var ru syscall.Rusage
	syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

// TestThroughput measures a local transfer with and without the link
// sealing layer. It runs only with FERRY_BENCH=1:
//
//	FERRY_BENCH=1 go test -run TestThroughput -v ./internal/xfer/
func TestThroughput(t *testing.T) {
	if os.Getenv("FERRY_BENCH") == "" {
		t.Skip("set FERRY_BENCH=1")
	}
	const size = 256 << 20
	src := filepath.Join(t.TempDir(), "big")
	writeRandom(t, src, size)
	m, err := Scan(src)
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 3; run++ {
		for _, sealed := range []bool{false, true} {
			pair := linktest.PairClassical
			if sealed {
				pair = linktest.Pair
			}
			a, b := pair(t, link.Options{Lanes: 4})
			dest := t.TempDir()
			done := make(chan error, 1)
			c0, t0 := cpuTime(), time.Now()
			go func() {
				o, err := ReadOffer(b)
				if err == nil {
					_, err = Receive(context.Background(), b, o, dest, nil, nil)
				}
				done <- err
			}()
			if _, err := Send(context.Background(), a, src, m, nil, nil); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			wall, cpu := time.Since(t0), cpuTime()-c0
			t.Logf("run %d sealed=%-5v %7.1f MB/s  cpu %5.2fs for %5.2fs wall (%.2f cores)",
				run, sealed, float64(size)/1e6/wall.Seconds(), cpu.Seconds(), wall.Seconds(), cpu.Seconds()/wall.Seconds())
			a.Close()
			b.Close()
			os.RemoveAll(dest)
		}
	}
}
