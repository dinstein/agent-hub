package discovery

import (
	"encoding/json"
	"slices"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// The two searchable fields a downstream server publishes besides the name
// and the description: the tool's title, and its top-level parameters.
// Both are untrusted text and both are bounded the way descriptions are, so
// a server can make neither one expensive to index nor broad enough to
// match every query.
const (
	// MaxTitleTokens bounds the title. A title is a short display name; one
	// long enough to need more is not a title, and the field it fills
	// weighs more than a description.
	MaxTitleTokens = 16
	// MaxParamTokens bounds everything the parameters contribute together:
	// names, descriptions and enumerated values.
	MaxParamTokens = MaxDescriptionTokens
)

// titleOf returns the tool's display title: the title member, or the
// title in its annotations when the member is empty (the 2025-03-26 shape,
// which had the title in annotations only).
func titleOf(def mcp.ToolDef) string {
	if def.Title != "" {
		return def.Title
	}
	if len(def.Annotations) == 0 {
		return ""
	}
	var a struct {
		Title string `json:"title"`
	}
	if json.Unmarshal(def.Annotations, &a) != nil {
		return ""
	}
	return a.Title
}

// paramTokens tokenises the top-level parameters of a tool's input schema:
// each property's name, its description, and its string enum values, in
// property-name order, stopping at MaxParamTokens. Sorting comes first
// because JSON object order does not survive decoding into a map, and the
// bound must cut the same tokens every time.
//
// Only the top level is read. Nested objects are where schemas grow, and the
// words an agent searches with name what a tool takes, not how the pieces
// of it are shaped. A schema that does not decode contributes nothing.
func paramTokens(schema json.RawMessage) []string {
	var s struct {
		Properties map[string]struct {
			Description string            `json:"description"`
			Enum        []json.RawMessage `json:"enum"`
		} `json:"properties"`
	}
	if len(schema) == 0 || json.Unmarshal(schema, &s) != nil {
		return nil
	}
	names := make([]string, 0, len(s.Properties))
	for n := range s.Properties {
		names = append(names, n)
	}
	slices.Sort(names)

	var out []string
	add := func(text string) bool {
		out = append(out, indexWords(text, MaxParamTokens-len(out))...)
		return len(out) < MaxParamTokens
	}
	for _, n := range names {
		p := s.Properties[n]
		if !add(n) || !add(p.Description) {
			break
		}
		for _, raw := range p.Enum {
			var v string
			if json.Unmarshal(raw, &v) != nil {
				continue // only strings are words
			}
			if !add(v) {
				return out
			}
		}
	}
	return out
}
