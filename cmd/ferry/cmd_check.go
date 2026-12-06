package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"github.com/ZahakJ/ferry/internal/msg"
	"github.com/ZahakJ/ferry/internal/policy"
	"path/filepath"
	"strings"
	"time"

	"github.com/ZahakJ/ferry/internal/agent"
	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/link"
	"github.com/ZahakJ/ferry/internal/rv"
	"github.com/ZahakJ/ferry/internal/session"
)

// cmdCheck tests each thing ferry needs, in the order it needs them, and
// says plainly what each result means.
func cmdCheck(ctx context.Context, o *out, args []string) error {
	args, err := parse(flag.NewFlagSet("check", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	cfg, err := session.LoadConfig()
	if err != nil {
		return err
	}
	type result struct {
		Name   string `json:"name"`
		OK     bool   `json:"ok"`
		Detail string `json:"detail"`
	}
	var results []result
	report := func(name string, ok bool, detail string) {
		results = append(results, result{name, ok, detail})
		mark := o.green("✓")
		if !ok {
			mark = o.red("✗")
		}
		o.result("%s %-12s %s", mark, name, detail)
	}

	id, err := keys.Load()
	switch {
	case errors.Is(err, keys.ErrNoIdentity):
		report("identity", true, "none yet; one is made the first time you pair")
	case err != nil:
		report("identity", false, err.Error())
	default:
		cs, _ := keys.LoadContacts()
		report("identity", true, fmt.Sprintf("%s (%s), %d contact(s)", id.Name, id.Public().ID(), len(cs)))
		var classical []string
		for _, n := range cs.Names() {
			if !cs[n].PQ() {
				classical = append(classical, n)
			}
		}
		if w, err := msg.OpenWithheld(keys.Dir()); err == nil {
			if rs, _ := w.Since(0, "", ""); len(rs) > 0 {
				last := rs[len(rs)-1]
				report("withheld", false, fmt.Sprintf("%d authentic message(s) refused by post-quantum policy, kept in %s (see `ferry withheld`); latest from %s: %s",
					len(rs), filepath.Join(keys.Dir(), "withheld.jsonl"), last.Contact, last.Withheld))
			}
		}
		report("policy", true, policyLine())
		switch {
		case len(classical) == 0:
			report("post-quantum", true, "every contact uses hybrid X25519 + ML-KEM-768 key exchange")
		case policy.Strict():
			report("post-quantum", false, fmt.Sprintf("not yet hybrid, so unreachable under the hybrid-only policy: %s. Each needs an updated ferry; its key is then learned the first time both machines talk live", strings.Join(classical, ", ")))
		default:
			report("post-quantum", false, fmt.Sprintf("classical-only until they run an updated ferry: %s", strings.Join(classical, ", ")))
		}
	}

	if cfg.Rendezvous == "" {
		report("rendezvous", false, "not set: ferry config rendezvous <multiaddr>")
		o.event("check", map[string]any{"results": results})
		return fmt.Errorf("%w: %v", errUnreachable, session.ErrNoRendezvous)
	}
	t0 := time.Now()
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	node, err := rv.Dial(cctx, cfg.Rendezvous, nil)
	cancel()
	if err != nil {
		report("rendezvous", false, err.Error())
	} else {
		report("rendezvous", true, fmt.Sprintf("reached in %s", time.Since(t0).Round(time.Millisecond)))
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if err := node.Reserve(rctx); err != nil {
			report("signaling", false, err.Error()+" (contacts could not reach this machine)")
		} else {
			report("signaling", true, "the rendezvous will pass contacts' connection requests to this machine")
		}
		cancel()
		node.Close()
	}

	gctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	lo := cfg.LinkOptions(gctx, 1)
	if cfg.Port > 0 {
		switch bound, pub := link.FixedPort(lo); {
		case !bound:
			report("port", false, fmt.Sprintf("udp %d is taken (by `ferry up`?); this run uses any free port", cfg.Port))
		case len(pub) > 0:
			report("port", true, fmt.Sprintf("udp %d, also offered as %s:%d for a router port forward", cfg.Port, strings.Join(pub, ", "), cfg.Port))
		default:
			report("port", true, fmt.Sprintf("udp %d", cfg.Port))
		}
	}
	cands, err := link.Gather(gctx, lo)
	cancel()
	if err != nil {
		report("network", false, err.Error())
	} else {
		var host, srflx []string
		for _, c := range cands {
			switch c.Type {
			case "host":
				host = append(host, c.Address)
			case "srflx":
				srflx = append(srflx, c.Address)
			}
		}
		report("local", len(host) > 0, strings.Join(uniq(host), " "))
		if len(srflx) > 0 {
			report("public", true, strings.Join(uniq(srflx), " ")+" (from STUN; direct connections are likely)")
		} else {
			report("public", false, "STUN gave no public address: this network seems to block UDP, so direct connections will likely fail. Try another network, or a VPN or tailnet")
		}
	}
	if agent.Running() {
		report("agent", true, "ferry up is running")
	} else {
		report("agent", true, "not running (start with `ferry up` to stay reachable)")
	}
	o.event("check", map[string]any{"results": results})
	for _, r := range results {
		if !r.OK && (r.Name == "rendezvous" || r.Name == "signaling") {
			return fmt.Errorf("%w: ferry cannot work until the rendezvous is reachable", errUnreachable)
		}
	}
	return nil
}

func uniq(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range s {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// policyLine states the key-exchange policy in force for this command.
func policyLine() string {
	if policy.Strict() {
		return "hybrid-only: every session, pairing and mailbox message uses X25519 + ML-KEM-768; peers without it are refused"
	}
	return "classical allowed for this command only (--allow-classical): peers without post-quantum support use X25519 alone"
}

// cmdWithheld lists authentic messages the post-quantum policy refused,
// and lets the owner clear a contact's or deliver them to the inbox.
func cmdWithheld(ctx context.Context, o *out, args []string) error {
	fs := flag.NewFlagSet("withheld", flag.ContinueOnError)
	clear := fs.String("clear", "", "delete every withheld message from this contact")
	release := fs.String("release", "", "move every withheld message from this contact into the inbox")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	w, err := msg.OpenWithheld(keys.Dir())
	if err != nil {
		return err
	}
	switch {
	case *clear != "" && *release != "":
		return usagef("use --clear or --release, not both")
	case *clear != "":
		rs, err := w.Take(*clear)
		if err != nil {
			return err
		}
		o.say("Deleted %d withheld message(s) from %s.", len(rs), *clear)
		o.event("withheld_cleared", map[string]any{"contact": *clear, "count": len(rs)})
		return nil
	case *release != "":
		st, err := msg.OpenStore(keys.Dir())
		if err != nil {
			return err
		}
		rs, err := w.Take(*release)
		if err != nil {
			return err
		}
		for _, r := range rs {
			r.Seq, r.Withheld = 0, ""
			if _, err := st.Add(&r); err != nil {
				return err
			}
		}
		o.say("%s moved %d withheld message(s) from %s into the inbox. They were refused because they were not sealed with post-quantum key exchange (or used an unexpected key); treat their privacy accordingly.", o.red("!"), len(rs), *release)
		o.event("withheld_released", map[string]any{"contact": *release, "count": len(rs)})
		return nil
	}
	rs, err := w.Since(0, "", "")
	if err != nil {
		return err
	}
	if len(rs) == 0 {
		o.say("No withheld messages.")
		return nil
	}
	for _, r := range rs {
		if !o.json {
			o.result("%s", o.dim("withheld: "+r.Withheld))
		}
		printRecord(o, r)
	}
	o.say("Clear with `ferry withheld --clear <contact>`, or deliver with `ferry withheld --release <contact>`.")
	return nil
}
