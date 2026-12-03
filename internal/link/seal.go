package link

// The sealing layer. WebRTC protects a link with DTLS 1.2, whose ECDHE key
// exchange a future quantum computer could break on a recording. When the
// session that set up the link used the hybrid X25519 + ML-KEM-768
// handshake and both sides agreed to it (secure.CapLinkAEAD, inside the
// signed transcript), every message on every channel is also sealed with
// AES-256-GCM under keys from that handshake, so the data is as safe as
// the handshake.
//
// Frame, one per data-channel message:
//
//	off  len  field
//	0    8    sequence number, big endian, per channel and direction
//	8    n    AES-256-GCM ciphertext of the message
//	8+n  16   tag
//
// nonce = channel (4 bytes, big endian: 0 for control, 1+i for lane i) ‖
// sequence (8 bytes); associated data = "ferry link v1" ‖ channel ‖
// sequence. Each direction has its own key, so a nonce is never reused,
// and a frame cannot be moved to another channel or reflected back. The
// message length is the frame length, which the tag covers.
//
// On the ordered control channel the sequence must be exactly the next
// one: a dropped, reordered or replayed frame fails, and the link stops.
// Lanes are unordered by design (pieces carry their own place), so there
// a sliding window accepts each sequence number once; an authentic frame
// older than the window is dropped, a replay kills the lane. A missing
// piece is caught by the transfer itself: every file's hash travels on
// the control channel.

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"errors"
	"io"
	"sync"

	"github.com/pion/datachannel"
)

const (
	seqLen = 8
	tagLen = 16
	// Overhead is what sealing adds to each message.
	Overhead = seqLen + tagLen
	// maxSeq stops a channel long before its sequence numbers could wrap.
	maxSeq = 1 << 62
	// window is how far behind the newest frame a lane frame may arrive.
	window = 1 << 16
)

// ErrSealed means a frame failed to open: tampered, replayed, out of
// order, or from the wrong channel. The channel is dead after it.
var ErrSealed = errors.New("link frame failed authentication")

// ErrExhausted means a channel sent so many frames that its sequence
// numbers ran out; it refuses to send more rather than reuse a nonce.
var ErrExhausted = errors.New("link channel exhausted its sequence numbers")

var linkAD = []byte("ferry link v1")

type sealedRW struct {
	rw      datachannel.ReadWriteCloser
	ch      uint32
	ordered bool

	wmu  sync.Mutex
	send cipher.AEAD
	wseq uint64
	wbuf []byte

	rmu  sync.Mutex
	recv cipher.AEAD
	// Stale counts authentic lane frames dropped for being older than
	// the window.
	Stale uint64
	next  uint64 // ordered: the next sequence expected
	top   uint64 // unordered: highest sequence seen + 1 (0: none yet)
	seen  []uint64
	rbuf  []byte
	dead  error
}

func newGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// seal wraps one channel. sendKey and recvKey are this side's
// per-direction link keys.
func seal(rw datachannel.ReadWriteCloser, ch uint32, ordered bool, sendKey, recvKey []byte) (*sealedRW, error) {
	s, err := newGCM(sendKey)
	if err != nil {
		return nil, err
	}
	r, err := newGCM(recvKey)
	if err != nil {
		return nil, err
	}
	w := &sealedRW{rw: rw, ch: ch, ordered: ordered, send: s, recv: r}
	if !ordered {
		w.seen = make([]uint64, window/64)
	}
	return w, nil
}

func (s *sealedRW) nonceAD(seq uint64) (nonce, ad []byte) {
	var n [12]byte
	binary.BigEndian.PutUint32(n[:4], s.ch)
	binary.BigEndian.PutUint64(n[4:], seq)
	ad = append(append([]byte{}, linkAD...), n[:]...)
	return n[:], ad
}

func (s *sealedRW) Write(p []byte) (int, error) { return s.WriteDataChannel(p, false) }

// WriteDataChannel seals p as one frame. Everything is sent as binary.
func (s *sealedRW) WriteDataChannel(p []byte, _ bool) (int, error) {
	if len(p) > MaxMessage {
		return 0, errors.New("link message too large")
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	if s.wseq >= maxSeq {
		return 0, ErrExhausted
	}
	seq := s.wseq
	s.wseq++
	nonce, ad := s.nonceAD(seq)
	if cap(s.wbuf) < seqLen+len(p)+tagLen {
		s.wbuf = make([]byte, 0, seqLen+MaxMessage+tagLen)
	}
	f := binary.BigEndian.AppendUint64(s.wbuf[:0], seq)
	f = s.send.Seal(f, nonce, p, ad)
	// The SCTP layer copies the message, so the buffer can be reused.
	if _, err := s.rw.WriteDataChannel(f, false); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *sealedRW) Read(p []byte) (int, error) {
	n, _, err := s.ReadDataChannel(p)
	return n, err
}

// ReadDataChannel reads and opens one frame into p. Frames are
// authenticated before the sequence check, so only frames the peer really
// sent can move the window. On a lane, an authentic frame older than the
// window is dropped (the transfer's own hashes notice anything missing);
// any other failure kills the channel.
func (s *sealedRW) ReadDataChannel(p []byte) (int, bool, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if s.dead != nil {
		return 0, false, s.dead
	}
	if s.rbuf == nil {
		s.rbuf = make([]byte, MaxMessage+Overhead)
	}
	for {
		n, _, err := s.rw.ReadDataChannel(s.rbuf)
		if err != nil {
			return 0, false, err
		}
		if n < Overhead {
			return s.fail()
		}
		f := s.rbuf[:n]
		seq := binary.BigEndian.Uint64(f)
		if seq >= maxSeq {
			return s.fail()
		}
		if len(p) < n-Overhead {
			return 0, false, io.ErrShortBuffer
		}
		nonce, ad := s.nonceAD(seq)
		out, err := s.recv.Open(p[:0], nonce, f[seqLen:], ad)
		if err != nil {
			return s.fail()
		}
		switch s.check(seq) {
		case seqOK:
			s.accept(seq)
			return len(out), false, nil
		case seqStale:
			s.Stale++
			continue
		default:
			return s.fail()
		}
	}
}

const (
	seqOK = iota
	seqStale
	seqBad
)

func (s *sealedRW) fail() (int, bool, error) {
	s.dead = ErrSealed
	s.rw.Close()
	return 0, false, ErrSealed
}

// check classifies an authenticated seq: next in order (or unseen within
// the lane window), stale (lane only: older than the window), or bad
// (out of order on the control channel, or a replay).
func (s *sealedRW) check(seq uint64) int {
	if s.ordered {
		if seq == s.next {
			return seqOK
		}
		return seqBad
	}
	if seq >= s.top {
		return seqOK
	}
	if s.top-seq > window-1 {
		return seqStale
	}
	if s.seen[(seq/64)%(window/64)]&(1<<(seq%64)) != 0 {
		return seqBad
	}
	return seqOK
}

// accept records an authenticated seq.
func (s *sealedRW) accept(seq uint64) {
	if s.ordered {
		s.next++
		return
	}
	if seq >= s.top {
		// Clear the bits of sequence numbers the window slides past.
		from := s.top
		if seq+1-from > window {
			from = seq + 1 - window
		}
		for x := from; x <= seq; x++ {
			if x%64 == 0 && x+63 <= seq {
				s.seen[(x/64)%(window/64)] = 0
				x += 63
				continue
			}
			s.seen[(x/64)%(window/64)] &^= 1 << (x % 64)
		}
		s.top = seq + 1
	}
	s.seen[(seq/64)%(window/64)] |= 1 << (seq % 64)
}

func (s *sealedRW) Close() error { return s.rw.Close() }
