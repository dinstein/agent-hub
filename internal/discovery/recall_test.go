package discovery

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// recallCatalog loads testdata/recall_catalog.json: a catalogue shaped like
// the servers agents actually connect (snake_case, camelCase and kebab-case
// names, titles on some tools and not others, parameter schemas, Chinese
// descriptions), large enough that a word shared by many tools stops telling
// them apart. The servers are invented; none is a copy of a real one.
func recallCatalog(t *testing.T) []Tool {
	t.Helper()
	raw, err := os.ReadFile(goldenPath("recall_catalog.json"))
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		Server, Tool, Title, Description string
		Schema                           json.RawMessage
	}
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	out := make([]Tool, 0, len(entries))
	for _, e := range entries {
		exposed := e.Server + "__" + e.Tool
		out = append(out, Tool{Exposed: exposed, ServerID: e.Server, RawTool: e.Tool, Def: mcp.ToolDef{
			Name: exposed, Title: e.Title, Description: e.Description, InputSchema: e.Schema,
		}})
	}
	return out
}

// recallQuery is one labelled line of testdata/recall_queries.txt.
type recallQuery struct {
	query string
	want  []string // any one of these exposed names answers the query
}

func recallQueries(t *testing.T) []recallQuery {
	t.Helper()
	raw, err := os.ReadFile(goldenPath("recall_queries.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var out []recallQuery
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		want, query, ok := strings.Cut(line, "\t")
		if !ok || query == "" {
			t.Fatalf("recall_queries.txt:%d: want \"<names>\\t<query>\", got %q", n, line)
		}
		out = append(out, recallQuery{query: query, want: strings.Split(want, ",")})
	}
	return out
}

// TestSearchRecall ranks every labelled query against the recall catalogue
// and freezes, per query, the rank of the first wanted tool and what came
// first, under a summary of recall@1 and recall@5.
//
// The golden is a measurement, not a target: a ranking change rewrites it
// with -update, and its diff is the evidence of what the change gained and
// what it cost, query by query. The ranking golden (TestGoldenRanking) says
// the order did not drift; this one says whether it got better.
func TestSearchRecall(t *testing.T) {
	tools := recallCatalog(t)
	s := New(Options{Mode: ModeLazy, Tools: tools})
	queries := recallQueries(t)

	var body strings.Builder
	at1, at5 := 0, 0
	for _, rq := range queries {
		for _, w := range rq.want {
			if _, ok := s.Lookup(w); !ok {
				t.Fatalf("query %q wants %q, which is not in the catalogue", rq.query, w)
			}
		}
		res, err := s.Search(SearchRequest{Query: rq.query, Limit: MaxSearchLimit}, nil)
		if err != nil {
			t.Fatalf("query %q: %v", rq.query, err)
		}
		rank := 0
		for i, h := range res.Hits {
			if slices.Contains(rq.want, h.Tool) {
				rank = i + 1
				break
			}
		}
		switch {
		case rank == 1:
			at1++
			at5++
		case rank > 1 && rank <= 5:
			at5++
		}
		mark, top := "-", "(none)"
		if rank > 0 {
			mark = fmt.Sprint(rank)
		}
		if len(res.Hits) > 0 {
			top = res.Hits[0].Tool
		}
		fmt.Fprintf(&body, "%-2s of %-2d top=%-34s %q\n", mark, res.Matched, top, rq.query)
	}
	head := fmt.Sprintf("queries=%d recall@1=%d recall@5=%d\n"+
		"rank of the first wanted tool (- = not returned), of how many matched, then the top hit\n",
		len(queries), at1, at5)
	assertGolden(t, "recall.txt", []byte(head+body.String()))
}
