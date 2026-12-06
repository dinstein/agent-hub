package tier_test

import (
	"encoding/json"
	"testing"

	"github.com/dinstein/agent-hub/internal/tier"
)

// ToolTier is the derivation the token tier gate, the intent variants and
// every allowlist UI downstream agree on, so each branch is pinned — in
// particular the two that look alike and are not: NO annotations object
// (destructive, fail-closed) versus an EMPTY one (write, docs/architecture.md#what-a-call-passes-through).
func TestToolTierDerivation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		annotations string
		want        tier.Tier
	}{
		{"absent", ``, tier.Destructive},
		{"null", `null`, tier.Destructive},
		{"unparsable", `{"readOnlyHint":`, tier.Destructive},
		{"not an object", `"readOnlyHint"`, tier.Destructive},
		{"empty object", `{}`, tier.Write},
		{"unrelated fields only", `{"title":"Read a file"}`, tier.Write},
		{"readOnly true", `{"readOnlyHint":true}`, tier.Read},
		{"readOnly false", `{"readOnlyHint":false}`, tier.Write},
		{"destructive true", `{"destructiveHint":true}`, tier.Destructive},
		{"destructive false", `{"destructiveHint":false}`, tier.Write},
		{"readOnly wins over destructive", `{"readOnlyHint":true,"destructiveHint":true}`, tier.Read},
		{"readOnly false plus destructive true", `{"readOnlyHint":false,"destructiveHint":true}`, tier.Destructive},
	}
	for _, tc := range cases {
		var raw json.RawMessage
		if tc.annotations != "" {
			raw = json.RawMessage(tc.annotations)
		}
		if got := tier.ToolTier(raw); got != tc.want {
			t.Errorf("%s: ToolTier(%s) = %q, want %q", tc.name, tc.annotations, got, tc.want)
		}
	}
}
