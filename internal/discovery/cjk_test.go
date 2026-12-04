package discovery

import (
	"slices"
	"testing"
)

// cjkCorpus has the shape of a bilingual catalogue: Chinese and an English
// gloss in one description, tool names in English.
func cjkCorpus() []Tool {
	raw := []struct{ server, tool, desc string }{
		{"weather", "get_forecast", "查询城市天气预报/Get the weather forecast for a city"},
		{"weather", "get_air_quality", "批量查询城市空气质量(指数/污染物)/Get air quality"},
		{"shot", "capture_screen", "截取屏幕截图并保存为图片/Capture a screenshot of the screen"},
		{"chat", "send_message", "发送聊天消息给指定用户/Send a chat message to a user"},
		{"fs", "read_file", "Read the contents of a file from disk."},
	}
	out := make([]Tool, 0, len(raw))
	for _, r := range raw {
		out = append(out, Tool{Exposed: r.server + "__" + r.tool, ServerID: r.server,
			RawTool: r.tool, Def: defWithDesc(r.desc)})
	}
	return out
}

func TestTokenizeSplitsAtScriptBoundary(t *testing.T) {
	got := tokenize("截图screenshot 空气质量PM25 スクリーンショットを撮って", 0)
	want := []string{"截图", "screenshot", "空气质量", "pm25", "スクリーンショットを撮って"}
	if !slices.Equal(got, want) {
		t.Fatalf("tokenize = %q, want %q", got, want)
	}
}

func TestSpacelessPiecesDropFillerRunes(t *testing.T) {
	cases := map[string][]string{
		"帮我截个图":         {"截", "图"},
		"发送聊天消息":        {"发送聊天消息"},
		"スクリーンショットを撮って": {"スクリーンショット", "撮"},
		"ファイルを読み込む":     {"ファイル", "読", "込"},
		"コピーする":         {"コピー"},
		"しらべる":          {"しらべる"},
		"我的":            nil,
	}
	for in, want := range cases {
		if got := spacelessPieces(in); !slices.Equal(got, want) {
			t.Errorf("spacelessPieces(%q) = %q, want %q", in, got, want)
		}
	}
}

// The queries that found nothing, or only by luck, before this change.
func TestCJKQueriesFindTools(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: cjkCorpus()})
	cases := []struct{ query, top string }{
		{"帮我截个图", "shot__capture_screen"},
		{"截图", "shot__capture_screen"},
		{"城市天气预报", "weather__get_forecast"}, // inside a run, not the whole of it
		{"发送聊天消息", "chat__send_message"},
		{"给用户发消息", "chat__send_message"},
		{"截图screenshot", "shot__capture_screen"},
	}
	for _, c := range cases {
		res, err := s.Search(SearchRequest{Query: c.query}, nil)
		if err != nil {
			t.Fatalf("%q: %v", c.query, err)
		}
		if len(res.Hits) == 0 || res.Hits[0].Tool != c.top {
			t.Errorf("%q: hits = %v, want %s first", c.query, hitNames(res.Hits), c.top)
		}
	}
}

// A phrase neither description contains whole still reaches both tools
// that share most of its bigrams — before, only a query equal to an entire
// run between punctuation matched anything.
func TestCJKPhraseMatchesByBigrams(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: cjkCorpus()})
	res, err := s.Search(SearchRequest{Query: "城市天气质量"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := hitNames(res.Hits)
	for _, want := range []string{"weather__get_forecast", "weather__get_air_quality"} {
		if !slices.Contains(got, want) {
			t.Errorf("hits = %v, want %s among them", got, want)
		}
	}
}

// A spaceless term does not count against a tool with no such text, so
// "截图 file" is "file" to an English-only tool, not half a match.
func TestSpacelessTermsCountOnlyForSpacelessTools(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: cjkCorpus()})
	res, err := s.Search(SearchRequest{Query: "截图 read file"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(hitNames(res.Hits), "fs__read_file") {
		t.Fatalf("hits = %v, want fs__read_file among them", hitNames(res.Hits))
	}
	// And a query of only spaceless terms reaches no English-only tool.
	res, err = s.Search(SearchRequest{Query: "截图"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(hitNames(res.Hits), "fs__read_file") {
		t.Fatalf("an English-only tool matched a Chinese-only query: %v", hitNames(res.Hits))
	}
}

// Unrelated Chinese must not match on a stray shared rune: a two-rune piece
// needs its bigram, and one rune alone is a single weak term.
func TestCJKMissesStayMisses(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: cjkCorpus()})
	for _, q := range []string{"翻译文档", "股票行情"} {
		res, err := s.Search(SearchRequest{Query: q}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Matched != 0 {
			t.Errorf("%q matched %v, want nothing", q, hitNames(res.Hits))
		}
	}
}

// One run with no spaces cannot grow the index without bound.
func TestSpacelessIndexIsBounded(t *testing.T) {
	long := make([]rune, 0, 3*maxSpacelessGrams)
	for i := range 3 * maxSpacelessGrams {
		long = append(long, rune(0x4E00+i%2000))
	}
	got, sp := indexTokens([]string{string(long)})
	if !sp || len(got) != maxSpacelessGrams {
		t.Fatalf("indexTokens gave %d entries (spaceless=%v), want exactly %d", len(got), sp, maxSpacelessGrams)
	}
}

// The bound cuts a run's tail, never its head: lengthening only the end of
// a description must not turn a query for its opening words into a miss.
func TestSpacelessBoundKeepsTheHead(t *testing.T) {
	filler := make([]rune, 0, 2*maxSpacelessGrams)
	for i := range 2 * maxSpacelessGrams {
		filler = append(filler, rune(0x4E00+i%2000))
	}
	for _, n := range []int{10, len(filler)} {
		s := New(Options{Mode: ModeLazy, Tools: []Tool{
			tool("shot", "capture", "截图"+string(filler[:n])),
		}})
		res, err := s.Search(SearchRequest{Query: "截图"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if res.Matched != 1 {
			t.Errorf("description of %d runes: matched %d, want the tool", n+2, res.Matched)
		}
	}
}

// A mixed query keeps the tool described only in Chinese, as it keeps the
// one described only in English.
func TestMixedScriptQueryKeepsEitherScript(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("cap", "grab", "截取屏幕截图"),
		tool("shot", "capture", "Capture a screenshot."),
	}})
	res, err := s.Search(SearchRequest{Query: "截图 screenshot"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := hitNames(res.Hits)
	for _, want := range []string{"cap__grab", "shot__capture"} {
		if !slices.Contains(got, want) {
			t.Errorf("hits = %v, missing %s", got, want)
		}
	}
}

// A verb inflected differently in query and description still matches:
// Japanese through its stem kanji, Korean through its first syllable.
func TestInflectedCJKVerbsMatch(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: []Tool{
		tool("shot", "capture", "スクリーンショットを撮る"),
		tool("fs", "read", "파일을 읽습니다"),
	}})
	for q, want := range map[string]string{
		"スクリーンショットを撮って": "shot__capture",
		"파일 읽기": "fs__read",
	} {
		res, err := s.Search(SearchRequest{Query: q}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := hitNames(res.Hits); len(got) == 0 || got[0] != want {
			t.Errorf("%q: hits = %v, want %s first", q, got, want)
		}
	}
}
