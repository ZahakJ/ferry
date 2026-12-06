# Security

## Reporting a problem

Please report vulnerabilities privately through GitHub's
"Report a vulnerability" button on this repository, not in a public issue.
You will get an answer within a week.

## Threat model

ferry connects two machines whose owners trust each other. Everything
else on the path is assumed hostile: the network, and the rendezvous that
introduces the two sides. File data goes directly between the two
machines and never through a server.

### What each party can and cannot do

**Someone on the network** (your café's Wi-Fi, your ISP) sees that you
talk to a rendezvous and, later, to the other machine's IP address, and
roughly how much you send. They cannot read or change anything: every byte is
encrypted and authenticated.

**The rendezvous** sees which ferry identities are online, when two of
them meet, the slot number of a code, and the size and timing of sealed
signaling and mailbox messages. It cannot:

- read anything: signaling and mailbox messages are sealed with keys it
  never sees, and file data never passes through it;
- learn or guess a code's words: they are never sent; CPace reveals
  nothing about them, even to an active attacker;
- put itself in the middle: the WebRTC offers that name each side's DTLS
  key fingerprint are sealed under the pairing or contact keys, and the
  key agreement is bound to both sides' network identities;
- impersonate a contact: contact sessions are authenticated by long-term
  Ed25519 keys exchanged at pairing.

It can refuse service, delay or drop messages. ferry then fails; it does
not fail open.

**Someone who learns a code** before it is used can take the transfer or
the pairing in your place. Codes are meant to be read aloud or sent
privately, and are good for one attempt. Pairing ends with two words shown
on both screens; if they differ, someone was in the middle: run
`ferry forget <name>` and pair again.

**Someone guessing a code** gets exactly one try: a wrong guess makes both
sides abandon the code. With 31 bits of secret words, one guess succeeds
about once in two billion tries.

**A paired contact** can send you messages and files, and can see that you
are online. They cannot make your machine run anything. The one exception
you can opt into is `ferry pipe`: if you run `ferry up --allow-pipe 2222`,
a paired contact can open a TCP connection to port 2222 on this machine's
localhost (127.0.0.1), and to no other port or address. It is off by
default, granted per port, never to anyone unpaired, and every pipe opened
or refused is logged by `ferry up`. Whatever listens on an allowed port
(sshd, say) does its own authentication, and what a contact can do through
it is what that service allows. ferry never
executes received content. Received files are saved without their execute
bit, and every name in a received folder that tools or coding agents act
on is saved under a plain name, at any depth: `.git` as `dot-git`,
`.envrc` as `dot-envrc`, `CLAUDE.md` and `AGENTS.md` as
`received-CLAUDE.md` and `received-AGENTS.md`. So nothing lands where a
tool would act on it by name. A person receiving a project from someone
they trust can keep the names and execute bits inside the folder with
`ferry get --as-sent`; the agent (`ferry up`) and the MCP server never do.
Fetched files are named `ferry-<n>-<name>`. A contact can run one
transfer at a time, and only if the files fit in the free space; the MCP
server tells the model that received text is untrusted and is not to be
followed without the user's consent. A future job runner (running
commands on request) will be off by default and need a per-contact
allowlist you write yourself.

**Someone with access to your machine** can read `~/.config/ferry`
(mode 0700): your identity key, contacts and message log. ferry does not
defend against that; use disk encryption.

### Forward secrecy and quantum computers

Live sessions use fresh ephemeral keys (X25519 and ML-KEM-768 for contact
sessions, CPace plus ML-KEM-768 for codes, DTLS for data), so recorded
traffic stays private even if a long-term key later leaks. Contact and
code sessions combine X25519 with ML-KEM-768, so a recording stays private
even from a future quantum computer as long as either holds.

Mailbox envelopes to an updated contact are sealed to its X25519 and
ML-KEM-768 keys with a fresh sender key per envelope, so a later theft of
the sender's keys does not open them; a theft of the recipient's keys
does, since a mailbox cannot have recipient forward secrecy. ferry
delivers live whenever both sides are online.

ferry is hybrid-only. Every contact session, code session (`ferry pair`,
`ferry send` by code) and pairing must use X25519 together with ML-KEM-768,
with sealed link data, and every mailbox envelope ferry writes is version
2. A peer that offers only the classical exchange is refused, with a
message that the other side needs an updated ferry; a classical (version 1)
envelope that arrives is not delivered but kept in `withheld.jsonl` and
reported. `ferry contacts` and `ferry check` state the policy and name
every contact whose post-quantum key is not known yet, since those cannot
be reached.

A contact paired while its machine ran an older ferry does not need to be
paired again. Once that machine runs a current ferry, the first live
session between the two (both online: a `ferry send`, `ferry get --from`,
or a message while both run `ferry up`) is hybrid, and each side learns
and pins the other's signed ML-KEM key. The mailbox alone cannot do this
between two hybrid-only machines, since neither may send the other a
classical envelope; they need that one live session.

The one way to talk to an older ferry is the `--allow-classical` flag,
given before a single foreground command (`ferry --allow-classical send
...`). It is never stored, it prints a warning every time, the long-running
commands (`ferry up`, `ferry mcp`) refuse it, and it does not reach a
running background agent (the command refuses rather than pass it on). With it, the older behavior applies: contacts not yet
pinned may use the classical exchange and version 1 envelopes, and ferry
says so each time.

File and pipe data travel over WebRTC DTLS 1.2, whose ECDHE is classical.
When both sides agree in the hybrid handshake (`link-aes256gcm/1`), every
data-channel message is also sealed with AES-256-GCM under keys from that
handshake, so a recorded transfer is as safe as the handshake. The
layer is required; only with `--allow-classical` and an older peer is it
off, and that session is reported as classical.

Still classical: CPace and the Ed25519 signatures authenticate
classically, which matters only to an attacker with a quantum computer at
the time of the session; and the libp2p connection to the rendezvous
(Noise, X25519), which carries only sealed signaling and envelopes. Someone
who records that connection and later breaks X25519 learns who talked to
the rendezvous and when, not what was said.

Limits, stated plainly:

- Stripping. Under the default hybrid-only policy an attacker on the path
  cannot force a classical session or code session: a missing offer is
  refused, pinned or not. With `--allow-classical`, the older limits come
  back for that command: until two contacts have pinned each other, an
  active attacker can strip the hybrid offer and both sides fall back to
  the classical exchange (reported, not refused), and every code session
  can be forced to classical the same way.
- With `--allow-classical`, the `q` field in classical envelopes and the
  rule that accepts classical envelopes written before the pin are policy,
  not cryptography: an attacker who can break X25519 and holds an old
  signed envelope can replay its announcement. Under the default policy no
  classical envelope is delivered. The rendezvous holds envelopes and can
  delay or withhold them in either case.
- Upgrading is one-way per contact pair. An older ferry cannot read v2
  envelopes and throws them away, and when it rewrites its contacts file
  it drops the pins. Once a machine has run this ferry, go back to an
  older one only after forgetting and re-pairing its contacts.
- Authentic messages that the policy refuses (a classical envelope, or one
  under a different post-quantum key) are not delivered and not destroyed:
  ferry keeps up to 100 per contact in `withheld.jsonl` and reports them in
  `ferry check` and the log. Beyond that, further ones stay in the mailbox
  (which expires them) until `ferry withheld --clear` or `--release` makes
  room.

### What ferry relies on

| purpose | construction | implementation |
|---|---|---|
| code to key | CPace over ristretto255 | filippo.io/cpace, github.com/gtank/ristretto255 |
| sealed signaling | ChaCha20-Poly1305, counter nonces, per-direction keys from HKDF-SHA256 | golang.org/x/crypto |
| contact sessions | ephemeral X25519 + ML-KEM-768 (HKDF-SHA256 combiner), Ed25519 signatures over the transcript | Go standard library |
| mailbox envelopes | XChaCha20-Poly1305, key from ML-KEM-768 + ephemeral and static X25519 + HKDF | Go standard library, golang.org/x/crypto |
| data | WebRTC: DTLS 1.2, SCTP; inside it AES-256-GCM link sealing with keys from the hybrid handshake | pion, Go standard library |
| integrity | BLAKE3 per 256 KiB piece and per file | lukechampine.com/blake3 |
| rendezvous transport | libp2p Noise | go-libp2p |

No cryptography is implemented in ferry itself; it composes the libraries
above. The CPace package is small and readable but has not had a formal
audit.

### Integrity

Each piece of a file carries its BLAKE3 hash, checked before it is written.
Each file is hashed whole as it lands and compared with the sender's hash
before it gets its real name. Received paths are checked so that nothing
can be written outside the destination folder.
