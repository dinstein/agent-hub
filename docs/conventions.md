# Conventions

This file registers the things you do not get to change casually. Changing it means changing an
architectural convention. It carries nothing you can read off the tree.

**Sections are cited by anchor, not by number.** A heading's slug travels with it when the file is
reordered, and renaming one breaks the citation loudly — `TestDocReferencesResolve` resolves every
`docs/*.md#anchor` in the tree, and refuses a `§N` aimed at a document that does not number its
headings. The three that still number are `guide.md`, `status/*` and `subsystems/gui.md`; there the
numbers are an interface other files cite, and renumbering silently redirects them.

## Frozen identifiers

ABI as of v1: users' configuration and other clients' launch scripts hardcode them.

| Item | Value |
|---|---|
| Go module | `github.com/dinstein/agent-hub` |
| Remote repository | `git@github.com:dinstein/agent-hub.git` |
| Required binary | `agenthub` |
| Optional GUI binary | `agenthub-gui` |
| Data directory name | `AgentHub` (release) / `AgentHubDev` (dev, a sibling directory) |
| env prefix | `AGENTHUB_*`, stripped wholesale when spawning a downstream |
| Control socket | `<run>/ctl.sock`; on Windows `\\.\pipe\agenthub-ctl-<sha8(SID)>` |

The repository name `agent-hub` deliberately differs from the product and binary name `agenthub`, and is
**not** part of the frozen set.

**Channel separation is a property of the binary, not of an environment variable.** `main.channel`
defaults to `"dev"`, and only a build made explicitly for release resolves to the installed location.
**Failure direction: a build that forgot to declare its channel gets the dev directory** — wrong that way
costs one sandbox, wrong the other burns the one-shot OAuth refresh token in the user's real
installation. `AGENTHUB_DATA_DIR` still overrides both.

## Package layout

Which package holds what is [architecture.md#the-packages](architecture.md#the-packages). What follows is
only what you cannot read off `ls internal/`.

### Exactly one of each

| The one … | Lives in | What "one" forbids |
|---|---|---|
| MCP protocol facade | `internal/mcp` (+ `transport`) | any other package touching protocol implementation, and any third-party MCP library anywhere |
| execution pipeline | `internal/pipeline` | a second call path. Direct calls and `call_tool` both go through `pipeline.Execute`, and tests assert their gate counters match; a new path must carry the same assertion |
| semantic-write implementation | `internal/confops` | the CLI and the control plane owning separate copies of "what it means to add a server" |
| provenance for an exposed name | `router.RouteOf` | splitting on `__` — a server id or a tool name may itself contain `__` |
| governance surface | the scope chain | a second place that decides what a caller may see |

Four packages are **leaves on purpose**: `internal/tier`, `internal/platform`, `internal/logx`,
`internal/guard/*`. `tier` is the instructive one — seven packages need to say the word "read", and none
should import another to do it. It used to live in `pipeline`, which turned rule 3's failing case into an
**import cycle rather than a lint error**.

### Dependency directions

The source of truth is [.golangci.yml](../.golangci.yml). The in-house protocol facade keeps
bounded reads, cancellation, reverse RPC handling and the stdio stderr window under local
control. An implementation swap should remain inside the facade.

### Retired names

They show up in early material; never use them.

| Old name | Canonical |
|---|---|
| `internal/controlapi`, `internal/control` | `internal/ctlapi` (DTOs and client live in the public `api` package) |
| `internal/vault` | `internal/secrets` |
| `internal/secure/{integrity,injection,ssrf,audit}` | `internal/guard/*` — but only `ssrf` survived, as `netguard` |
| `internal/accesslog` | `internal/calllog`. `<data>/audit` became `<data>/calls`, `access.jsonl` became `calls.jsonl` (the old name stays READABLE forever — an authenticated ledger does not restate its own history), the CLI group `audit` became `calls` with the old settings kept as aliases, and `/v1/audit/*` became `/v1/calls/*`. The vault key `__audit_encryption__` does **not** move: it is what every existing installation's key is filed under |
| `internal/integrity`, `internal/approval`, `internal/audit` | **Nothing.** Removed with the old runtime governance surface. `internal/calllog` is a new local ledger with no permission role, not a forwarding address; `internal/audit`'s one surviving primitive, the multi-writer JSONL append, is `internal/jsonl` |
| `internal/savings` | **Nothing** ([decision 0009](decisions/0009-savings-ledger-removed.md)); `agenthub activity`, its only reader, went with it |
| `internal/gatewaymode` | `internal/gateway` |
| `internal/downstream/transport` | `internal/mcp/transport` |
| `package skill` | `package skills` |
| `agenthub tool ls / inspect / allow` | `agenthub server tool …`; the shim is gone and the old spelling is a usage error |
| `agenthub tool allow <server> a b` | `agenthub server tool allow <server> --only a,b` |
| `agenthub tool allow <server>` (bare = block all) | `agenthub server tool allow <server> --none` |
| `agenthub tool allow <server> --clear` | `agenthub server tool allow <server> --all` |
| `agenthub profile tools <profile> <server>` | `agenthub profile tool allow …` |
| `agenthub server tool ls --rules` | `agenthub server ls` / `server inspect`. `--rules` is still accepted as a hidden, deprecated spelling; deleting it is outstanding |
| the execute pipeline inside `internal/gateway` | a standalone `internal/pipeline` |
| `catalog.Snapshot` | `router.Catalog`; `internal/catalog` is the curated *server* catalogue |

## Command naming

The [CLI tree tests](../internal/cli/tree_test.go) pin command names and aliases. Command help
describes the current surface. See [decision 0007](decisions/0007-tool-commands-live-under-server.md)
for the shared server and profile syntax and [decision 0008](decisions/0008-rules-are-read-where-they-are-stored.md)
for the distinction between a rule and its effect.

The bundled manual is its own verb because it describes the running binary. The skill
library handles text from other sources.

### `add` and `enable` are separate primitives, and stay that way

`server add` writes the definition and **nothing else**: no connection, no probe, and the entry lands
disabled. `server enable` puts a server into service, and that is where the connection probe lives.
Folded together, `enabled` would mean both *the user wants this* and *it answered a probe*. Two
consequences that must not be simplified away: **the probe reports, it never vetoes**, so a transient
outage never becomes a configuration change; and **composition belongs to the caller** — `catalog add` and
`auth login` each offer one action over the two, and the primitives stay separate.

## Capability boundaries

See [Windows status](status/windows.md) for runtime verification gaps and
[skills](subsystems/skills.md#capability-boundaries) for materialization limits.
Team-level scoping is outside the current configuration model.

### Three things that must never be retrofitted

1. **The composite vault key** `(serverID, scopeName)`, defaulting to `_global` — retrofitting it would
   touch every singleton in the token store, callback server and refresh coordinator.
2. **Registry self-write suppression** — without it every self-write costs a reload cycle.
3. **X-Request-Id end to end**: the response header is written before the handler runs, error bodies carry
   it, and the log line for the failure carries the same value.

## Reference-code policy

| Source | License | Usage |
|---|---|---|
| [mcpproxy-go](https://github.com/smart-mcp-proxy/mcpproxy-go) | MIT / Go | **reference only, never copy code** |
| [toolport](https://github.com/tsouth89/toolport) | MIT / Rust | a different language; likewise a design reference only |

**A bound learned from them is not copied code.** Two constants come across verbatim —
`internal/httpbridge`'s ingress limits and `clients.MaxConfigSize` — and both are what the policy permits:
a number is a finding *about* the problem, and rederiving a different one would be worse, not more
independent. What may never cross is the implementation around it.

The root `NOTICE` records the design references: academic honesty, not a license obligation.

## MCP protocol scope

**Two protocol generations are spoken, on both faces.** `mcp.SupportedVersions` is the list, newest first,
and it is the only place either direction reads what it accepts.

- The **read side** probes with `server/discover` and falls back to the `initialize` handshake only on
  proof the server answered *and is old*, or when a stdio discovery probe reaches its own deadline.
  An error code the specification reserves for itself is proof of
  the opposite: only a modern server produces one, so it propagates rather than triggering a fallback that
  would send `initialize` to a server that does not implement it.
- The **exposure side** answers `server/discover` with that same list, and a request carrying the
  per-request `_meta` puts the session in stateless mode. `initialize` negotiates the **stateful family
  only**: a client declaring `2026-07-28` there gets the default instead, because echoing it would promise
  per-request `_meta` semantics on a session that used the handshake 2026 removed.
- **Transport support is asymmetric by direction**: the read side speaks stdio, streamable-http and legacy
  HTTP+SSE; the exposure side speaks streamable-http only. That rule is about the 2024-11-05 two-endpoint
  binding, and it never covered streamable HTTP's own server→client stream.
- **Both generations are offered the out-of-band notification stream on the HTTP face** — `GET` on
  ≤ 2025-11-25, `subscriptions/listen` on 2026-07-28. Refusing it left a client served a tool set that
  could go stale forever while `initialize` handed it `{"tools":{"listChanged":true}}`: this face was
  promising a channel it had decided not to build.
- **The two directions are still not symmetric, and the reasons differ.** AgentHub *asks* every
  streamable-http downstream for the server→client stream, because it is the only channel by which such a
  downstream can report a tool-set change. What remains asymmetric is the vocabulary: the read side
  accepts whatever a downstream sends, while the exposure side acknowledges only what it can actually
  produce, because 2026-07-28's acknowledgement is the only place a client learns that a type it
  subscribed to will never arrive.

**`mcp.ProtocolVersion` does not name the version this tree targets, and flipping it to 2026 is wrong.**
It stays at `2025-11-25` because every context that reads it is definitionally pre-2026. The 2026-07-28
declaration travels per-request in `_meta`, and `MCP-Protocol-Version` is read back out of that `_meta`
rather than from this constant, because the header and the body MUST agree and `server/discover` declares
2026 before anything is negotiated.

### Upstream deprecation tracking

No removal is scheduled earlier than 2027-07-28 and every seam is in place. Each use site carries a
`// DEPRECATED-UPSTREAM(<feature>, earliest-removal: <date>)` comment, so one grep finds them all.

**`earliest-removal` is a removal date or the literal `none`, and never the date a feature was
deprecated.** HTTP+SSE is the case that needs the word: it is deprecated with no removal planned, and its
markers once carried a date already past in the field a sweep looks at to decide what may be deleted.

| Feature | Deprecated in | Dependency point | Migration seam |
|---|---|---|---|
| the `initialize` handshake | 2026-07-28 | the stateful session path, both faces | **landed**: `server/discover` plus per-request `_meta` |
| `ping` | 2026-07-28 | liveness on the stateful path | none needed — a stateless request carries its own context |
| roots | 2026-07-28 | `${ROOT}` and derived-instance keying | **in place**: `RootSource` |
| sampling | 2026-07-28 | one of the isolation arguments | none needed — the conclusion is independently supported |
| DCR | 2026-07-28 | the OAuth discovery chain | **in place**: `ClientRegistrar` |
| logging | 2026-07-28 | downstream log forwarding | none needed — the logging surface is first-party |
| HTTP+SSE transport | 2025-03-26 | one of the three transports | kept on the read side; no new exposure side |

## The hot-reload path

Three things not to get wrong. The path is
[flows.md#config-hot-reload](flows.md#config-hot-reload) and the mechanism is
[subsystems/registry.md](subsystems/registry.md); these rulings are what the mechanism exists to
satisfy.

1. **Self-write suppression.** When a process writes `profiles.json` itself, fsnotify reports the event
   just the same, so the payload is registered in a bounded TTL set *before* writing and the watcher
   ignores anything that hits it.
2. **The generation criterion is "the generation read ≥ the generation applied"**, never "equals the
   event's `Rev`". The change notification carries no snapshot, so the reader re-reads the file itself; an
   equality test leaves rapid successive writes stuck on an old version, waiting for an event that will
   never come again.
3. **A reload may only keep a connection whose definition did not move**, which makes `specEqual` and
   `dockerEqual` complete-or-nothing: a field they do not compare is a field whose edit leaves the old
   connection running under the old definition. `internal/gateway`'s `specequal_fields_test.go` checks
   both against their structs field by field, and records why each skipped field cannot reach them.

## Collaboration conventions

See [repository instructions](../AGENTS.md) and the [commit template](../.gitmessage).

## Engineering conventions

Wire names, ordering, and recovery wording are compatibility commitments. Change a golden
output only when the intended change includes the client-visible contract.

### Every depguard constraint must have a failing case

A probe must type-check and fail for the intended depguard rule. Each control must pass.
The CI proof also fails if the linter was unavailable.

### Three classes of test have been in CI from day one

Golden, cross-process concurrency, and daemon-crash tests cover client-visible behavior.
The subprocess fake downstream is required for modern MCP negotiation.
