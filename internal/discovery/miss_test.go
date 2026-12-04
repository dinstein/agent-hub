package discovery

import (
	"encoding/json"
	"strings"
	"testing"
)

// The miss reply is wording an agent reads and acts on, so it is a golden.
func TestGoldenMissReply(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: corpus()})
	out, res := s.HandleSearch(json.RawMessage(`{"query":"quantum flux"}`), nil)
	if out.IsError || res.Matched != 0 {
		t.Fatalf("expected a non-error miss, got isError=%v matched=%d", out.IsError, res.Matched)
	}
	var blocks []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(out.Content, &blocks); err != nil {
		t.Fatal(err)
	}
	assertGolden(t, "search_miss.txt", []byte(blocks[0].Text+"\n"))
}

// A catalogue far larger than the budget stays within it, keeps the tail,
// names every server it can and counts the rest — on a server count small
// enough to fit and on one that is not.
func TestMissReplyIsBounded(t *testing.T) {
	for _, servers := range []int{10, 400} {
		var tools []Tool
		for sv := range servers {
			id := "server-" + itoa(sv)
			for i := range 70 {
				raw := "fetch_some_rather_long_tool_name_number_" + itoa(i)
				tools = append(tools, Tool{Exposed: id + "__" + raw, ServerID: id, RawTool: raw,
					Def: defWithDesc("x")})
			}
		}
		s := New(Options{Mode: ModeLazy, Tools: tools})
		got := s.missReply()
		if len(got) > MissReplyMaxBytes {
			t.Fatalf("%d servers: reply is %d bytes, over the %d bound", servers, len(got), MissReplyMaxBytes)
		}
		if !strings.HasSuffix(got, missTail) {
			t.Fatalf("%d servers: the tail was cut: %q", servers, got[len(got)-80:])
		}
		if !strings.Contains(got, "more") {
			t.Fatalf("%d servers: nothing says the listing is partial", servers)
		}
		if servers == 10 && strings.Count(got, "\n- ") != 10 {
			t.Fatalf("10 servers fit, but %d lines were written:\n%s", strings.Count(got, "\n- "), got)
		}
		if servers == 400 && !strings.Contains(got, "more servers.") {
			t.Fatalf("400 servers cannot fit, and the rest were not counted:\n%s", got)
		}
	}
}

// Raw names, never exposed handles: the reply is search material.
func TestMissReplyNamesRawTools(t *testing.T) {
	s := New(Options{Mode: ModeLazy, Tools: corpus()})
	got := s.missReply()
	if strings.Contains(got, "__") {
		t.Fatalf("the miss reply carries an exposed name:\n%s", got)
	}
	if empty := New(Options{Mode: ModeLazy}).missReply(); strings.Contains(empty, "- ") {
		t.Fatalf("no visible server, yet the reply lists one: %q", empty)
	}
}

// One server whose line cannot fit its share is skipped, and the servers
// after it are still listed.
func TestMissReplySkipsAnOversizedLine(t *testing.T) {
	var tools []Tool
	tools = append(tools, tool("a"+strings.Repeat("x", 61), "run", "x"))
	for sv := range 31 {
		tools = append(tools, tool("s"+itoa(sv), "run", "x"))
	}
	got := New(Options{Mode: ModeLazy, Tools: tools}).missReply()
	if n := strings.Count(got, "\n- s"); n != 31 {
		t.Fatalf("listed %d of the 31 short servers:\n%s", n, got)
	}
	if !strings.Contains(got, "and 1 more server.\n") {
		t.Fatalf("the skipped server was not counted:\n%s", got)
	}
	if len(got) > MissReplyMaxBytes {
		t.Fatalf("reply is %d bytes, over the bound", len(got))
	}
}
