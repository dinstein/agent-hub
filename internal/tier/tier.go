// Package tier is the operation-tier vocabulary of docs/architecture.md#what-a-call-passes-through
// (read | write | destructive) — the one ladder the whole repository
// counts on.
//
// It is a standard-library-only leaf because both planes name a tier: the
// pipeline gates calls by it and the control plane mints tokens carrying it.
// Inside internal/pipeline it would force ctlapi to import the execution
// package to say "read", and the depguard proof that pipeline never imports
// ctlapi would become an import cycle instead of a lint violation.
package tier

import (
	"bytes"
	"encoding/json"
)

// Tier is a caller credential's operation tier. The empty string means "no
// tier authority": stdio callers are the human's own session and carry no
// agent token, so the tier gate has nothing to enforce for them. The same
// three values classify TOOLS (see ToolTier) and name the intent variants
// of internal/discovery — one ladder, no parallel enumeration.
type Tier string

// The tiers, in escalation order.
const (
	Read        Tier = "read"
	Write       Tier = "write"
	Destructive Tier = "destructive"
)

// tierRank orders the ladder. An unrecognised tier ranks 0, below every
// real tier, so it covers nothing (fail-closed: a typo in a stored token
// denies rather than escalates).
func tierRank(t Tier) int {
	switch t {
	case Read:
		return 1
	case Write:
		return 2
	case Destructive:
		return 3
	default:
		return 0
	}
}

// Valid reports whether t is one of the three frozen tier values. It is
// the validation predicate for stored credentials and CLI input.
func Valid(t Tier) bool { return tierRank(t) > 0 }

// Covers reports whether a caller holding tier `caller` may invoke a
// tool classified as `tool`. Coverage is by RANK, not equality: a write
// credential may call read tools, a destructive credential may call
// anything. (The intent VARIANTS of internal/discovery use exact equality
// instead — see the doc there for why the two rules differ.)
//
// Failure direction: an unrecognised caller tier covers nothing.
func Covers(caller, tool Tier) bool {
	return tierRank(caller) >= tierRank(tool) && tierRank(caller) > 0
}

// ToolTier classifies a downstream tool into the operation ladder from its
// verbatim annotations JSON (docs/architecture.md#what-a-call-passes-through "tier is derived from downstream annotations"):
//
//	annotations field absent / null / unparsable → destructive
//	readOnlyHint == true                         → read
//	destructiveHint == true                      → destructive
//	destructiveHint == false                     → write
//	annotations object present, neither hint set  → write
//
// The first and the last line are the delicate ones, and they are NOT the
// same case:
//
//   - NO annotations object at all means the server told us nothing. That is
//     the fail-closed case frozen by docs/conventions.md#engineering-conventions (determinism is the contract) ("unknown annotations mean
//     destructive"): an unannotated tool must never be reachable with a
//     read-only credential.
//   - An annotations object that simply stays silent about destructiveHint
//     is a server that DID describe itself; docs/architecture.md#what-a-call-passes-through reads that silence
//     as write, and that is what the tier ladder does.
//
// `{}` therefore answers write, not destructive, even though destructive is
// the MCP spec default for a missing hint. This function feeds coarse
// credential separation and the intent variants, where treating every
// silent-but-annotated tool as destructive would collapse the ladder to a
// single tier.
//
// It has TWO readers. internal/pipeline's tier gate compares the result
// against the caller's credential; internal/discovery re-exports it
// (variants.go) to decide which call_tool_read / _write / _destructive door
// a tool sits behind. The second reader is why `{}` answering write is not a
// private choice: change it and every silent-but-annotated tool moves door
// in lazy mode, which is exactly what an agent's tool allow list is written
// against.
func ToolTier(annotations json.RawMessage) Tier {
	trimmed := bytes.TrimSpace(annotations)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Destructive
	}
	var a struct {
		ReadOnlyHint    *bool `json:"readOnlyHint"`
		DestructiveHint *bool `json:"destructiveHint"`
	}
	if err := json.Unmarshal(trimmed, &a); err != nil {
		return Destructive // unparsable: fail-closed
	}
	if a.ReadOnlyHint != nil && *a.ReadOnlyHint {
		return Read
	}
	if a.DestructiveHint != nil {
		if *a.DestructiveHint {
			return Destructive
		}
		return Write
	}
	return Write
}
