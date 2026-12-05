package discovery

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzSearchQuery drives the two inputs of a search that this hub did not
// write: the query an agent composed, and a tool description a downstream
// server published. Both go through tokenize, the spaceless-script pass
// (cjk.go) and the stem stripper, and the description is indexed under a
// size bound a hostile server would try to defeat.
//
// Properties: nothing panics; every content term is non-empty valid UTF-8
// with no stop word and no stop rune in it; a hit has a positive score; and
// the same inputs rank identically twice, because determinism is the
// contract the goldens rely on.
func FuzzSearchQuery(f *testing.F) {
	for _, s := range [][2]string{
		{"read file", "Read the contents of a file from disk."},
		{"take a screenshot of the page", "Capture a screenshot."},
		{"帮我截个图", "截取屏幕截图并保存为图片/Capture a screenshot"},
		{"截图screenshot", "查询城市天气预报/Get the weather forecast for a city"},
		{"スクリーンショットを撮って", "スクリーンショットを撮る"},
		{"generation", "Generate an image"},
		{"getTicket", "searchTicketsUsingHTTPQuery returns aBCd"},
		{"ー", "ーーー"},
		{"\xff\xfe", "\x00\xff"},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, query, desc string) {
		q, err := Validate(query)
		if err == nil {
			for _, term := range q.Terms {
				if term == "" || !utf8.ValidString(term) {
					t.Fatalf("term %q from %q is empty or invalid UTF-8", term, query)
				}
				if stopWords[term] {
					t.Fatalf("stop word %q survived as a term", term)
				}
				if strings.ContainsFunc(term, func(r rune) bool { return stopRunes[r] }) {
					t.Fatalf("term %q still holds a stop rune", term)
				}
			}
		}
		tools := []Tool{{Exposed: "s__t", ServerID: "s", RawTool: "t", Def: defWithDesc(desc)}}
		s := New(Options{Mode: ModeLazy, Tools: tools})
		a, errA := s.Search(SearchRequest{Query: query}, nil)
		b, errB := s.Search(SearchRequest{Query: query}, nil)
		if (errA == nil) != (errB == nil) {
			t.Fatalf("the same query failed once and not the other time: %v / %v", errA, errB)
		}
		if errA != nil {
			return
		}
		if !slices.Equal(hitNames(a.Hits), hitNames(b.Hits)) || a.Trace.TopScore != b.Trace.TopScore {
			t.Fatalf("search is not deterministic: %v/%d vs %v/%d",
				hitNames(a.Hits), a.Trace.TopScore, hitNames(b.Hits), b.Trace.TopScore)
		}
		for _, h := range a.Hits {
			if h.Score <= 0 {
				t.Fatalf("hit %s has score %d", h.Tool, h.Score)
			}
		}
	})
}
