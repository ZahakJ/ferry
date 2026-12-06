package msg

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Record is one entry in the local message log.
type Record struct {
	Seq     int64     `json:"seq"`
	Dir     string    `json:"dir"` // in | out
	Contact string    `json:"contact"`
	At      time.Time `json:"at"`  // when this machine logged it
	Via     string    `json:"via"` // direct | mailbox
	// Classical marks a message that travelled under classical-only key
	// exchange (an older ferry on the other side), not post-quantum.
	Classical bool `json:"classical,omitempty"`
	// Withheld says why an authentic message was refused by policy and
	// kept aside instead of delivered (withheld.jsonl only).
	Withheld string   `json:"withheld,omitempty"`
	Msg      *Message `json:"msg"`
}

// Store is an append-only log of messages, shared safely between
// processes on one machine with a file lock. Sequence numbers only grow,
// so "everything after N" is a stable cursor.
type Store struct {
	path string
	// perContact, if set, caps how many records one contact may have.
	perContact int
}

// WithheldPerContact caps withheld.jsonl per contact, so a contact (or
// an older ferry stuck in a loop) cannot fill the disk with messages the
// policy refuses.
const WithheldPerContact = 100

// ErrFull means a contact already has the most records a capped log
// keeps.
var ErrFull = errors.New("log full for this contact")

// OpenStore opens (or creates) the log in dir.
func OpenStore(dir string) (*Store, error) { return openStore(dir, "messages.jsonl") }

// OpenWithheld opens the log of authentic messages refused by policy
// (a downgrade, or a changed post-quantum key), kept for the owner.
func OpenWithheld(dir string) (*Store, error) {
	s, err := openStore(dir, "withheld.jsonl")
	if s != nil {
		s.perContact = WithheldPerContact
	}
	return s, err
}

func openStore(dir, name string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Store{path: filepath.Join(dir, name)}, nil
}

func (s *Store) locked(write bool, f func(*os.File) error) error {
	flags := os.O_RDONLY | os.O_CREATE
	if write {
		flags = os.O_RDWR | os.O_CREATE | os.O_APPEND
	}
	fh, err := os.OpenFile(s.path, flags, 0o600)
	if err != nil {
		return err
	}
	defer fh.Close()
	how := syscall.LOCK_SH
	if write {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(fh.Fd()), how); err != nil {
		return err
	}
	defer syscall.Flock(int(fh.Fd()), syscall.LOCK_UN)
	return f(fh)
}

// readAll reads every record. A damaged or oversized line is skipped, so
// one bad entry can never make the whole log unreadable.
func readAll(fh *os.File) ([]Record, error) {
	if _, err := fh.Seek(0, 0); err != nil {
		return nil, err
	}
	var out []Record
	br := bufio.NewReader(fh)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 && len(line) <= maxLine {
			var r Record
			if json.Unmarshal(line, &r) == nil && r.Msg != nil {
				out = append(out, r)
			}
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// maxLine bounds one stored record; real ones are far smaller.
const maxLine = 4 * MaxText

// Add logs r unless a message with the same ID and direction is already
// there. It fills in Seq and At and reports whether it was new.
func (s *Store) Add(r *Record) (bool, error) {
	added := false
	err := s.locked(true, func(fh *os.File) error {
		all, err := readAll(fh)
		if err != nil {
			return err
		}
		var last int64
		n := 0
		for _, x := range all {
			if x.Msg.ID == r.Msg.ID && x.Dir == r.Dir && x.Contact == r.Contact {
				*r = x
				return nil
			}
			last = max(last, x.Seq)
			if x.Contact == r.Contact {
				n++
			}
		}
		if s.perContact > 0 && n >= s.perContact {
			return ErrFull
		}
		r.Seq = last + 1
		if r.At.IsZero() {
			r.At = time.Now().UTC()
		}
		b, _ := json.Marshal(r)
		if _, err := fh.Write(append(b, '\n')); err != nil {
			return err
		}
		added = true
		return fh.Sync()
	})
	return added, err
}

// Take removes and returns every record of contact.
func (s *Store) Take(contact string) ([]Record, error) {
	var taken []Record
	err := s.locked(true, func(fh *os.File) error {
		all, err := readAll(fh)
		if err != nil {
			return err
		}
		var keep []byte
		for _, x := range all {
			if x.Contact == contact {
				taken = append(taken, x)
				continue
			}
			b, _ := json.Marshal(x)
			keep = append(append(keep, b...), '\n')
		}
		if len(taken) == 0 {
			return nil
		}
		if err := fh.Truncate(0); err != nil {
			return err
		}
		if _, err := fh.Write(keep); err != nil {
			return err
		}
		return fh.Sync()
	})
	return taken, err
}

// Since returns records after seq, optionally only for one contact and
// one direction ("" for any).
func (s *Store) Since(seq int64, contact, dir string) ([]Record, error) {
	var out []Record
	err := s.locked(false, func(fh *os.File) error {
		all, err := readAll(fh)
		for _, r := range all {
			if r.Seq > seq && (contact == "" || r.Contact == contact) && (dir == "" || r.Dir == dir) {
				out = append(out, r)
			}
		}
		return err
	})
	return out, err
}

// Last returns the highest sequence number, 0 if empty.
func (s *Store) Last() (int64, error) {
	var last int64
	err := s.locked(false, func(fh *os.File) error {
		all, err := readAll(fh)
		for _, r := range all {
			last = max(last, r.Seq)
		}
		return err
	})
	return last, err
}
