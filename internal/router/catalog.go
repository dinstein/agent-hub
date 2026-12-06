package router

import "slices"

// Catalog is the tool-directory snapshot consumed by internal/scope
// (docs/subsystems/exposure.md#internalrouter, which is where the rule that
// this Catalog and internal/catalog — the curated SERVER directory — are
// different things is written down): every currently
// known server mapped to its ORIGINAL (raw) tool names. Exposed names never
// appear here — scope intersections are keyed by original names only
// (docs/model.md, invariant 1).
//
// Invariant: Servers values are sorted and deduplicated when built through
// NewCatalog. A Catalog is an immutable snapshot; callers must
// not mutate it after construction.
type Catalog struct {
	Servers map[string][]string // serverID -> sorted raw tool names
}

// NewCatalog builds a Catalog from raw tool names per server. The input is
// copied, sorted and deduplicated; the caller keeps ownership of its maps.
func NewCatalog(servers map[string][]string) Catalog {
	out := make(map[string][]string, len(servers))
	for id, tools := range servers {
		cp := make([]string, len(tools))
		copy(cp, tools)
		slices.Sort(cp)
		out[id] = slices.Compact(cp)
	}
	return Catalog{Servers: out}
}
