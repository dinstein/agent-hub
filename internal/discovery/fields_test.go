package discovery

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/dinstein/agent-hub/internal/mcp"
)

func TestTitleOf(t *testing.T) {
	cases := []struct {
		def  mcp.ToolDef
		want string
	}{
		{mcp.ToolDef{Title: "Get ticket", Annotations: json.RawMessage(`{"title":"Other"}`)}, "Get ticket"},
		{mcp.ToolDef{Annotations: json.RawMessage(`{"title":"Get ticket","readOnlyHint":true}`)}, "Get ticket"},
		{mcp.ToolDef{Annotations: json.RawMessage(`{"title":7}`)}, ""},
		{mcp.ToolDef{Annotations: json.RawMessage(`not json`)}, ""},
		{mcp.ToolDef{}, ""},
	}
	for i, c := range cases {
		if got := titleOf(c.def); got != c.want {
			t.Errorf("case %d: titleOf = %q, want %q", i, got, c.want)
		}
	}
}

// Parameters are read in name order, top level only, string enum values
// only, and a schema that does not decode contributes nothing.
func TestParamTokens(t *testing.T) {
	schema := `{"type":"object","properties":{
		"state":{"type":"string","enum":["open","closed",3,null]},
		"ticketKey":{"type":"string","description":"the ticket's key"},
		"filter":{"type":"object","properties":{"deepName":{"description":"not read"}}}}}`
	got := strings.Join(paramTokens(json.RawMessage(schema)), " ")
	want := "filter state open closed ticket key ticketkey the ticket s key"
	if got != want {
		t.Fatalf("paramTokens = %q, want %q", got, want)
	}
	for _, bad := range []string{``, `null`, `[]`, `{"properties":[]}`, `{`} {
		if got := paramTokens(json.RawMessage(bad)); len(got) != 0 {
			t.Errorf("paramTokens(%s) = %q, want nothing", bad, got)
		}
	}
}

// A hostile schema is indexed up to MaxParamTokens and no further, whatever
// it puts in names, descriptions or enums.
func TestParamTokensBounded(t *testing.T) {
	words := strings.Repeat("w ", 4*MaxParamTokens)
	props := map[string]any{}
	for _, n := range []string{"a", "b", "c"} {
		props[n] = map[string]any{"description": words, "enum": []string{words}}
	}
	raw, err := json.Marshal(map[string]any{"properties": props})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(paramTokens(raw)); got != MaxParamTokens {
		t.Fatalf("paramTokens produced %d tokens, want the bound %d", got, MaxParamTokens)
	}
}

// A title and a parameter find a tool, count as its name for the floors
// (the title) or only toward coverage (a parameter), and never make the
// query that tool's complete name: only the name itself can be escalated to.
func TestTitleAndParamsMatchButNeverName(t *testing.T) {
	tools := []Tool{{
		Exposed: "q__x7", ServerID: "q", RawTool: "x7",
		Def: mcp.ToolDef{
			Title: "Run SQL", Description: "Executes a statement.",
			InputSchema: json.RawMessage(`{"properties":{"database":{"type":"string"}}}`),
		},
	}}
	s := New(Options{Mode: ModeLazy, Tools: tools})
	g := NewSearchGuard()
	for range EscalateAfter + 1 {
		for _, q := range []string{"run sql", "sql database", "Run SQL"} {
			res, err := s.Search(SearchRequest{Query: q}, g)
			if err != nil {
				t.Fatal(err)
			}
			if res.Escalation.Fire {
				t.Fatalf("%q escalated to a tool it reached only through its title or parameters", q)
			}
			if got := hitNames(res.Hits); len(got) != 1 || got[0] != "q__x7" {
				t.Fatalf("%q: hits = %v, want q__x7", q, got)
			}
		}
	}
	// A parameter alone is not on the name: one term of two through a
	// parameter does not clear the floor.
	res, err := s.Search(SearchRequest{Query: "database backup"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Matched != 0 {
		t.Fatalf("a parameter-only partial match qualified: %v", hitNames(res.Hits))
	}
}
