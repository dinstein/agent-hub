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
		{"queries", "query"}, {"directories", "directory"}, {"entries", "entry"},
		{"processes", "process"}, {"addresses", "address"}, {"statuses", "status"},
		{"running", "run"}, {"getting", "get"}, {"stopped", "stop"},
		{"calling", "call"}, {"passing", "pass"},
	}
	for _, p := range same {
		if stem(p[0]) != stem(p[1]) {
			t.Errorf("stem(%q)=%q, stem(%q)=%q: want equal", p[0], stem(p[0]), p[1], stem(p[1]))
		}
	}
	// Short words stay whole, and non-ASCII is never cut.
	for _, w := range []string{"uses", "list", "read", "git", "process", "status", "address", "截图", "données"} {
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

// searchN runs the same query n times through one guard and returns the last
// result.
func searchN(t *testing.T, s *Surface, q string, n int) *SearchResult {
	t.Helper()
	g := NewSearchGuard()
	var last *SearchResult
	for range n {
		res, err := s.Search(SearchRequest{Query: q}, g)
		if err != nil {
			t.Fatalf("%q: %v", q, err)
		}
		last = res
	}
	return last
}

func tool(server, raw, desc string) Tool {
	return Tool{Exposed: server + "__" + raw, ServerID: server, RawTool: raw, Def: defWithDesc(desc)}
}

// A query that is a tool's full name finds that tool first, although a
// longer name sharing its words outscores it on terms, and only that tool
// is what the guard escalates to.
func TestFullNameComesFirst(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		// The metadata tool's description repeats the query's words, so on
		// terms alone it outscores the tool the query names.
		tool("fs", "read_file", "Return the contents of a path."),
		tool("fs", "read_file_metadata", "Read the metadata of a file."),
	}})
	for _, q := range []string{"fs__read_file", "read_file", "FS read file"} {
		res, err := s.Search(SearchRequest{Query: q}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := hitNames(res.Hits); len(got) != 2 || got[0] != "fs__read_file" {
			t.Errorf("%q: hits = %v, want fs__read_file first, then the metadata tool", q, got)
		}
	}
	if last := searchN(t, s, "fs__read_file", EscalateAfter); !last.Escalation.Fire ||
		last.Escalation.Tool != "fs__read_file" {
		t.Fatalf("escalation = %+v, want fs__read_file", last.Escalation)
	}
}

// Stop words are dropped from terms, not from names: a tool named about is
// found by "about".
func TestStopWordToolNameIsFound(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("info", "about", "Describe this server."),
		tool("fs", "read_file", "Read a file."),
	}})
	res, err := s.Search(SearchRequest{Query: "about"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitNames(res.Hits); len(got) != 1 || got[0] != "info__about" {
		t.Fatalf("hits = %v, want info__about", got)
	}
}

// Two servers with the same raw name: both listed, neither escalated to.
func TestSharedRawNameStaysAmbiguous(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("a", "search", "Search a."),
		tool("b", "search", "Search b."),
	}})
	last := searchN(t, s, "search", EscalateAfter)
	if last.Escalation.Fire {
		t.Fatalf("escalated to %s on a raw name two servers share", last.Escalation.Tool)
	}
	if got := hitNames(last.Hits); len(got) != 2 {
		t.Fatalf("hits = %v, want both tools", got)
	}
}

// A term naming two tools equally is no evidence for either of them.
func TestTiedNamedTermNeverEscalates(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("r", "read_report", "Open a stored item."),
		tool("r", "delete_report", "Remove a stored item."),
	}})
	if last := searchN(t, s, "report", EscalateAfter); last.Escalation.Fire {
		t.Fatalf("escalated to %s on a tie", last.Escalation.Tool)
	}
}

// A spaceless piece found inside a tool name is a substring, not the name:
// 报告 is in 读取报告 and 删除报告 alike. The full name still names.
func TestCJKSubstringNeverNames(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("r", "读取报告", "打开一份报告"),
		tool("r", "删除报告", "移除一份报告"),
	}})
	if last := searchN(t, s, "报告", EscalateAfter); last.Escalation.Fire {
		t.Fatalf("escalated to %s on a substring of two names", last.Escalation.Tool)
	}
	if last := searchN(t, s, "读取报告", EscalateAfter); !last.Escalation.Fire ||
		last.Escalation.Tool != "r__读取报告" {
		t.Fatalf("escalation = %+v, want the full name to escalate", last.Escalation)
	}
}

// A sentence whose one content word is a tool's name still finds the tool
// when nothing clears the coverage floor — and that fallback never makes the
// guard order the call.
func TestFallbackOnExactNameTerm(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("shot", "capture_screenshot", "Capture a screenshot of the screen."),
		tool("fs", "read_file", "Read a file."),
	}})
	last := searchN(t, s, "take a screenshot of the page", EscalateAfter)
	if got := hitNames(last.Hits); len(got) != 1 || got[0] != "shot__capture_screenshot" {
		t.Fatalf("hits = %v, want shot__capture_screenshot", got)
	}
	if last.Escalation.Fire {
		t.Fatal("a fallback hit escalated")
	}
}

// A fallback never displaces a candidate that cleared the floors.
func TestFallbackOnlyWhenNothingElse(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("shot", "capture_screenshot", "Capture a screenshot of the screen."),
		tool("page", "page_screenshot", "Take a screenshot of a web page."),
	}})
	res, err := s.Search(SearchRequest{Query: "take a screenshot of the page"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitNames(res.Hits); len(got) != 1 || got[0] != "page__page_screenshot" {
		t.Fatalf("hits = %v, want only page__page_screenshot", got)
	}
}

// Two handles with the same name key: the one the query spells byte for
// byte comes first and is the one escalated to, whatever the descriptions
// score.
func TestLiteralExposedNameBeatsNameKey(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("fs", "read_file", "Return the contents of a path."),
		tool("fs", "read__file", "Read the file from the fs disk."),
	}})
	for _, want := range []string{"fs__read_file", "fs__read__file"} {
		res, err := s.Search(SearchRequest{Query: " " + want + " "}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := hitNames(res.Hits); len(got) != 2 || got[0] != want {
			t.Errorf("%q: hits = %v, want %s first", want, got, want)
		}
		if last := searchN(t, s, want, EscalateAfter); !last.Escalation.Fire || last.Escalation.Tool != want {
			t.Errorf("%q: escalation = %+v, want %s", want, last.Escalation, want)
		}
	}
}

// A term in two names never escalates, even when a description breaks the
// tie between them: only a complete name names.
func TestPartialNameNeverEscalates(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("r", "read_report", "Retrieve the generated document."),
		tool("r", "delete_report", "Delete the report."),
	}})
	last := searchN(t, s, "report", EscalateAfter)
	if last.Escalation.Fire {
		t.Fatalf("escalated to %s on a partial name match", last.Escalation.Tool)
	}
	if got := hitNames(last.Hits); len(got) != 2 || got[0] != "r__delete_report" {
		t.Fatalf("hits = %v, want both, ranked as before", got)
	}
}

// One query keying to one tool's exposed name and to another's raw name
// names neither: both are listed, nothing is escalated to. Spelling a handle
// exactly still names it.
func TestNameKeyAcrossTiersStaysAmbiguous(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("fs", "read_file", "Read a file."),
		tool("read", "file", "Show a file record."),
	}})
	for _, q := range []string{"read file", "read_file"} {
		last := searchN(t, s, q, EscalateAfter)
		if last.Escalation.Fire {
			t.Errorf("%q escalated to %s, but keys to two complete names", q, last.Escalation.Tool)
		}
		if got := hitNames(last.Hits); len(got) != 2 {
			t.Errorf("%q: hits = %v, want both tools", q, got)
		}
	}
	if last := searchN(t, s, "read__file", EscalateAfter); !last.Escalation.Fire ||
		last.Escalation.Tool != "read__file" {
		t.Fatalf("escalation = %+v, want the literal handle read__file", last.Escalation)
	}
}

// A plural the floor used to drop: "run queries" must reach run_query, not
// only the tool whose description happens to hold the plural.
func TestPluralMeetsSingularName(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("db", "run_query", "Run a SQL query."),
		tool("jobs", "run_job", "Run a job; queries are queued."),
	}})
	res, err := s.Search(SearchRequest{Query: "run queries"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := hitNames(res.Hits); len(got) != 2 || got[0] != "db__run_query" {
		t.Fatalf("hits = %v, want db__run_query first", got)
	}
}

// A complete, unique name is confident whatever it scores: a one-rune CJK
// raw name escalates like a one-word ASCII one.
func TestOneRuneNameEscalates(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("x", "搜", "x"),
		tool("fs", "read_file", "Read a file."),
	}})
	if last := searchN(t, s, "搜", EscalateAfter); !last.Escalation.Fire || last.Escalation.Tool != "x__搜" {
		t.Fatalf("escalation = %+v, want x__搜", last.Escalation)
	}
}
