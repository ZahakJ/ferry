// Package policy holds ferry's key-exchange policy.
//
// ferry is hybrid-only: every contact session, code session, pairing and
// mailbox envelope uses X25519 together with ML-KEM-768, and a peer that
// cannot do that is refused. The one exception is an explicit escape hatch
// for talking to an older ferry: the --allow-classical flag before a
// single foreground command (`ferry --allow-classical send ...`); long-running
// commands (`up`, `mcp`) refuse it. It is never stored anywhere, and every use warns loudly.
package policy

import (
	"errors"
	"sync/atomic"
)

var allowClassical atomic.Bool

// AllowClassical reports whether this process may use the classical
// (X25519-only) exchange with peers that lack post-quantum support.
func AllowClassical() bool { return allowClassical.Load() }

// SetAllowClassical turns the escape hatch on or off for this process. Only
// the --allow-classical command-line flag (and tests) call it.
func SetAllowClassical(on bool) { allowClassical.Store(on) }

// Strict reports whether the hybrid-only policy is in force.
func Strict() bool { return !AllowClassical() }

// ErrClassicalPeer means the other side offered only the classical
// exchange. It is refused under the hybrid-only policy.
var ErrClassicalPeer = errors.New("the other side runs an older ferry without post-quantum (hybrid X25519 + ML-KEM-768) key exchange: it needs an updated ferry. This ferry is hybrid-only; to talk to it classically anyway, run this one command as `ferry --allow-classical <command>`")

// ErrNotHybrid means a contact's post-quantum key is not known yet, so
// nothing can be sealed to it under the hybrid-only policy.
var ErrNotHybrid = errors.New("this contact's post-quantum key is not known yet, so this ferry (hybrid-only) cannot seal a mailbox message to it. Its key is learned the first time both machines are online together and talk live (any `ferry send`, `ferry get --from`, or a message while both run `ferry up`), or from a message it leaves here; the other machine needs an updated ferry")

// Warning is printed on every use of the escape hatch.
const Warning = "WARNING: --allow-classical is on for this command. Peers without post-quantum support will use classical X25519 key exchange only: anyone recording this traffic can decrypt it once X25519 is broken (for example by a future quantum computer). Use it only to reach an old ferry you are about to update."
