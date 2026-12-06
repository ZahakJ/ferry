package msg

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/policy"
)

// Under the hybrid-only policy nothing is sealed in version 1.
func TestStrictNeverSealsV1(t *testing.T) {
	a, b := newID(t, "a"), newID(t, "b")
	if _, err := Seal(a, b.Public().Classical(), note(t, b.Public(), "x")); !errors.Is(err, policy.ErrNotHybrid) {
		t.Fatalf("version 1 envelope sealed: %v", err)
	}
	allowClassical(t)
	if env, err := Seal(a, b.Public().Classical(), note(t, b.Public(), "x")); err != nil || env[0] == v2 {
		t.Fatal("escape hatch did not seal version 1:", err)
	}
}

// A version 1 envelope is not opened as mail: it comes back authentic but
// withheld, with its sender's signed key announcement still learned.
func TestStrictWithholdsV1(t *testing.T) {
	a, b := newID(t, "a"), newID(t, "b")
	cs := keys.Contacts{"a": {Name: "a", Key: a.Public().Classical()}}
	for _, env := range [][]byte{mustOldSeal(t, a, b), mustSealV1(t, a, b)} {
		o, err := Open(b, cs, env)
		if !errors.Is(err, ErrClassical) || o == nil || o.Msg.Text != "x" {
			t.Fatalf("version 1 envelope not withheld: %v", err)
		}
	}
	o, _ := Open(b, cs, mustSealV1(t, a, b))
	if o.Learn == nil || !bytes.Equal(o.Learn.KEM, a.Public().KEM) {
		t.Fatal("announcement in a withheld envelope not learned")
	}
	allowClassical(t)
	if _, err := Open(b, cs, mustOldSeal(t, a, b)); err != nil {
		t.Fatal("escape hatch did not open version 1:", err)
	}
}

func mustOldSeal(t *testing.T, a, b *keys.Identity) []byte {
	env, err := oldSeal(a, b.Public(), note(t, b.Public(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// mustSealV1 is what a hybrid ferry that does not know b's key yet sends:
// version 1 with a signed announcement of its own ML-KEM key.
func mustSealV1(t *testing.T, a, b *keys.Identity) []byte {
	policy.SetAllowClassical(true)
	defer policy.SetAllowClassical(false)
	env, err := Seal(a, b.Public().Classical(), note(t, b.Public(), "x"))
	if err != nil {
		t.Fatal(err)
	}
	return env
}

// withheld.jsonl keeps at most WithheldPerContact records per contact.
func TestWithheldCap(t *testing.T) {
	w, err := OpenWithheld(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range WithheldPerContact + 5 {
		_, err := w.Add(&Record{Dir: "in", Contact: "a", Msg: &Message{ID: fmt.Sprint(i)}})
		if i < WithheldPerContact && err != nil {
			t.Fatal(err)
		}
		if i >= WithheldPerContact && !errors.Is(err, ErrFull) {
			t.Fatalf("record %d past the cap: %v", i, err)
		}
	}
	if _, err := w.Add(&Record{Dir: "in", Contact: "b", Msg: &Message{ID: "x"}}); err != nil {
		t.Fatal("cap is per contact:", err)
	}
}

// A pinned contact's classical envelope is withheld under the policy too,
// even the kinds the pre-strict rules accepted: one announcing the pinned
// key, and one written before the pin.
func TestStrictWithholdsV1FromPinnedContact(t *testing.T) {
	a, b := newID(t, "a"), newID(t, "b")
	env := mustSealV1(t, a, b) // announces a's pinned key
	for _, since := range []time.Time{time.Now().Add(-time.Hour), time.Now().Add(time.Hour)} {
		cs := keys.Contacts{"a": {Name: "a", Key: a.Public(), PQSince: since}}
		o, err := Open(b, cs, env)
		if !errors.Is(err, ErrClassical) || o == nil {
			t.Fatalf("classical envelope from a pinned contact delivered (pin %v): %v", since, err)
		}
	}
}

// Take removes one contact's records and keeps the rest.
func TestWithheldTake(t *testing.T) {
	w, _ := OpenWithheld(t.TempDir())
	for i, c := range []string{"a", "b", "a"} {
		w.Add(&Record{Dir: "in", Contact: c, Msg: &Message{ID: fmt.Sprint(i)}})
	}
	rs, err := w.Take("a")
	if err != nil || len(rs) != 2 {
		t.Fatal(len(rs), err)
	}
	left, _ := w.Since(0, "", "")
	if len(left) != 1 || left[0].Contact != "b" {
		t.Fatal("wrong records kept", left)
	}
	if _, err := w.Add(&Record{Dir: "in", Contact: "a", Msg: &Message{ID: "z"}}); err != nil {
		t.Fatal(err)
	}
}
