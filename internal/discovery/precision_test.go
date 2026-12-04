package discovery

import (
	"testing"
)

// A sentence made of filler around words no tool has must match nothing.
// Before stop words, "the", "of" and "a" alone matched most descriptions.
func TestStopWordsMatchNothing(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: corpus()})
	for _, q := range []string{"take a screenshot of the page", "the", "a an the of to"} {
		res, err := s.Search(SearchRequest{Query: q}, nil)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		if res.Matched != 0 {
			t.Errorf("%q matched %d tools (%v), want 0", q, res.Matched, hitNames(res.Hits))
		}
	}
}

// Three exact description matches sum past ConfidenceThreshold, and three
// identical searches must still not make SearchGuard order the call to a
// tool the query never named.
func TestDescriptionOnlyMatchNeverEscalates(t *testing.T) {
	tools := []Tool{{
		Exposed: "v__item_stats", ServerID: "v", RawTool: "item_stats",
		Def: defWithDesc("Report the size and line count of a file on the disk"),
	}}
	s := New(Options{Mode: ModeLazy, Tools: tools})
	g := NewSearchGuard()
	for i := range EscalateAfter + 1 {
		res, err := s.Search(SearchRequest{Query: "count file disk"}, g)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) == 0 && !res.Escalation.Fire {
			t.Fatal("expected the tool to be found")
		}
		if res.Escalation.Fire {
			t.Fatalf("search %d escalated on a tool the query never named", i+1)
		}
		if res.Trace.TopScore < ConfidenceThreshold {
			t.Fatalf("precondition: top score %d is below the threshold %d, so this test proves nothing",
				res.Trace.TopScore, ConfidenceThreshold)
		}
	}
}

// An exact tool-name hit still escalates: the guard is narrowed, not removed.
func TestNamedMatchStillEscalates(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: corpus()})
	g := NewSearchGuard()
	var last *SearchResult
	for range EscalateAfter {
		res, err := s.Search(SearchRequest{Query: "commit"}, g)
		if err != nil {
			t.Fatal(err)
		}
		last = res
	}
	if !last.Escalation.Fire || last.Escalation.Tool != "git__commit" {
		t.Fatalf("escalation = %+v, want it to fire on git__commit", last.Escalation)
	}
}

// Two thirds of the content terms, and one of them on the name unless all
// of them match.
func TestCoverageFloor(t *testing.T) {
	for n, want := range map[int]int{1: 1, 2: 2, 3: 2, 4: 3, 5: 4, 6: 4} {
		if got := coverageNeeded(n); got != want {
			t.Errorf("coverageNeeded(%d) = %d, want %d", n, got, want)
		}
	}
	tools := []Tool{
		{Exposed: "m__send_message", ServerID: "m", RawTool: "send_message",
			Def: defWithDesc("Send a chat message to a user.")},
		{Exposed: "f__read_file", ServerID: "f", RawTool: "read_file",
			Def: defWithDesc("Read a file and send its contents back to the user.")},
	}
	s := New(Options{Mode: ModeLazy, Tools: tools})
	// "send email user": send_message has send (name) + user (desc) = 2 of 3,
	// one on the name. read_file has send + user in its description only —
	// two of three, none on the name — and must not qualify.
	res, err := s.Search(SearchRequest{Query: "send email user"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitNames(res.Hits); len(got) != 1 || got[0] != "m__send_message" {
		t.Fatalf("hits = %v, want only m__send_message", got)
	}
	// Covering every term qualifies even through the description alone.
	res, err = s.Search(SearchRequest{Query: "contents back"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitNames(res.Hits); len(got) != 1 || got[0] != "f__read_file" {
		t.Fatalf("hits = %v, want f__read_file on full description coverage", got)
	}
}

func TestStem(t *testing.T) {
	same := [][2]string{
		{"searching", "search"}, {"generation", "generate"}, {"generating", "generated"},
		{"creates", "creation"}, {"files", "file"}, {"issues", "issue"}, {"reading", "read"},
		{"messages", "message"}, {"updates", "update"}, {"users", "user"}, {"commits", "commit"},
	}
	for _, p := range same {
		if stem(p[0]) != stem(p[1]) {
			t.Errorf("stem(%q)=%q, stem(%q)=%q: want equal", p[0], stem(p[0]), p[1], stem(p[1]))
		}
	}
	// Short words stay whole, and non-ASCII is never cut.
	for _, w := range []string{"uses", "list", "read", "git", "截图", "données"} {
		if stem(w) != w {
			t.Errorf("stem(%q) = %q, want it whole", w, stem(w))
		}
	}
}

// A stem match is weak evidence: it ranks like a prefix and never names.
func TestStemMatchIsWeak(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: corpus()})
	res, err := s.Search(SearchRequest{Query: "searching web"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) == 0 || res.Hits[0].Tool != "web__search_web" {
		t.Fatalf("hits = %v, want web__search_web first", hitNames(res.Hits))
	}
	g := NewSearchGuard()
	var last *SearchResult
	for range EscalateAfter {
		last, _ = s.Search(SearchRequest{Query: "searching"}, g)
	}
	if last.Escalation.Fire {
		t.Fatal("a stem-only name match escalated")
	}
}
