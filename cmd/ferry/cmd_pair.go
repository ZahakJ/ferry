package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/ZahakJ/ferry/internal/keys"
	"github.com/ZahakJ/ferry/internal/pair"
	"github.com/ZahakJ/ferry/internal/policy"
	"github.com/ZahakJ/ferry/internal/session"
)

func cmdPair(ctx context.Context, o *out, args []string) error {
	fs := flag.NewFlagSet("pair", flag.ContinueOnError)
	name := fs.String("name", "", "what to call them (default: the name they chose)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if *name != "" {
		if err := keys.CheckName(*name); err != nil {
			return usagef("%v", err)
		}
	}
	id, created, err := keys.LoadOrCreate()
	if err != nil {
		return err
	}
	if created {
		o.say("Made a new identity for this machine, called %s %s.", o.bold(id.Name), o.dim("(change it: ferry config name <name>)"))
	}
	cfg, err := session.LoadConfig()
	if err != nil {
		return err
	}
	var s *session.Session
	if len(pos) == 0 {
		s, err = session.Offer(ctx, cfg, session.PurposePair, func(c pair.Code) {
			o.event("code", map[string]any{"code": c.String()})
			if o.json {
				return
			}
			o.say("Tell the other person to run:")
			o.say("")
			o.result("    ferry pair %s", c)
			o.say("")
			o.say(o.dim("Say it out loud or send it privately. It works once. Waiting…"))
		})
	} else {
		code, perr := pair.Parse(strings.Join(pos, "-"))
		if perr != nil {
			return usagef("%v", perr)
		}
		s, err = session.Join(ctx, cfg, session.PurposePair, code)
	}
	if err != nil {
		return err
	}
	defer s.Close()
	peer, err := session.Introduce(s, id)
	if err != nil {
		return err
	}
	want := *name
	if want == "" {
		want = peer.Name
	}
	saved, err := session.Remember(want, peer)
	if err != nil {
		return err
	}
	// Open our mailbox now, so they can leave messages before we are next online.
	if ep, err := session.Online(ctx, cfg, id); err == nil {
		ep.Close()
	}
	o.say("%s Paired with %s. Both screens should show the same two words: %s", o.green("✓"), o.bold(saved), o.bold(s.SAS))
	if !peer.HasKEM() {
		o.say("%s %s runs an older ferry: messages and sessions with it use classical (X25519) key exchange only, not post-quantum, until it is updated.", o.red("!"), saved)
	}
	o.say("From now on:  ferry send %s ./file    ferry msg %s \"hello\"", saved, saved)
	o.event("paired", map[string]any{"name": saved, "id": peer.ID(), "check": s.SAS, "pq": peer.HasKEM()})
	return nil
}

func cmdContacts(ctx context.Context, o *out, args []string) error {
	args, err := parse(flag.NewFlagSet("contacts", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	cs, err := keys.LoadContacts()
	if err != nil {
		return err
	}
	var list []map[string]any
	for _, n := range cs.Names() {
		c := cs[n]
		list = append(list, map[string]any{"name": n, "id": c.Key.ID(), "paired": c.Paired, "pq": c.PQ(), "reachable": c.PQ() || policy.AllowClassical()})
	}
	if o.json {
		o.event("contacts", map[string]any{"contacts": list, "policy": policyLine(), "strict": policy.Strict()})
		return nil
	}
	if len(cs) == 0 {
		o.say("No contacts yet. Pair with someone: ferry pair")
		return nil
	}
	o.result("%s", o.dim("policy: "+policyLine()))
	for _, n := range cs.Names() {
		c := cs[n]
		kx := "post-quantum"
		switch {
		case !c.PQ() && policy.Strict():
			kx = o.red("not yet hybrid: unreachable until it runs an updated ferry and talks live once")
		case !c.PQ():
			kx = o.red("classical only")
		}
		o.result("%-16s %s  paired %s  %s", n, o.dim(c.Key.ID()), c.Paired.Local().Format("2006-01-02"), kx)
	}
	return nil
}

func cmdForget(ctx context.Context, o *out, args []string) error {
	args, err := parse(flag.NewFlagSet("forget", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	if len(args) != 1 {
		return usagef("usage: ferry forget <contact>")
	}
	errMissing := errors.New("missing")
	err = keys.UpdateContacts(func(cs keys.Contacts) error {
		if _, ok := cs[args[0]]; !ok {
			return errMissing
		}
		delete(cs, args[0])
		return nil
	})
	if errors.Is(err, errMissing) {
		_, err := findContact(args[0])
		return err
	}
	if err != nil {
		return err
	}
	o.say("Forgot %s. To talk again, pair again.", args[0])
	o.event("forgot", map[string]any{"name": args[0]})
	return nil
}

func cmdConfig(ctx context.Context, o *out, args []string) error {
	args, err := parse(flag.NewFlagSet("config", flag.ContinueOnError), args)
	if err != nil {
		return err
	}
	cfg, err := session.LoadConfig()
	if err != nil {
		return err
	}
	id, _ := keys.Load()
	show := func() {
		name := ""
		if id != nil {
			name = id.Name
		}
		o.event("config", map[string]any{"name": name, "rendezvous": cfg.Rendezvous, "lanes": cfg.Lanes, "port": cfg.Port, "dir": keys.Dir()})
		o.result("name             %s", name)
		o.result("rendezvous       %s", cfg.Rendezvous)
		lanes := "by size (2-16)"
		if cfg.Lanes > 0 {
			lanes = fmt.Sprint(cfg.Lanes)
		}
		o.result("lanes            %s", lanes)
		port := "any (pick a free one each time)"
		if cfg.Port > 0 {
			port = fmt.Sprintf("udp %d", cfg.Port)
		}
		o.result("port             %s", port)
		o.result("%s", o.dim("stored in "+keys.Dir()))
	}
	switch len(args) {
	case 0:
		show()
		return nil
	case 2:
	default:
		return usagef("usage: ferry config [name|rendezvous|lanes|port <value>]")
	}
	k, v := args[0], args[1]
	// Edit the file as written, without environment overrides.
	if cfg, err = session.LoadFileConfig(); err != nil {
		return err
	}
	switch k {
	case "name":
		if err := keys.CheckName(v); err != nil {
			return usagef("%v", err)
		}
		if id == nil {
			if id, _, err = keys.LoadOrCreate(); err != nil {
				return err
			}
		}
		if err := keys.UpdateIdentity(func(id *keys.Identity) error { id.Name = v; return nil }); err != nil {
			return err
		}
		o.say("This machine is now called %s. Contacts you pair with from now on will see that name.", v)
		return nil
	case "rendezvous":
		cfg.Rendezvous = v
	case "lanes":
		var n int
		if _, err := fmt.Sscan(v, &n); err != nil || n < 1 || n > 32 {
			return usagef("lanes is a number from 1 to 32")
		}
		cfg.Lanes = n
	case "port":
		var n int
		if _, err := fmt.Sscan(v, &n); err != nil || n < 0 || n > 65535 {
			return usagef("port is a UDP port number, or 0 for any")
		}
		cfg.Port = n
	default:
		return usagef("unknown setting %q; settings are name, rendezvous, lanes, port", k)
	}
	if err := cfg.Save(); err != nil {
		return err
	}
	o.say("Saved.")
	return nil
}

var errNoHelp = errors.New("no such help topic")
