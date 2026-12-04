package e2e_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestToolBudgetPreservesStructuredResults(t *testing.T) {
	for _, modern := range []bool{false, true} {
		version := "2025-11-25"
		if modern {
			version = "2026-07-28"
		}
		for _, mode := range []string{"full", "lazy"} {
			t.Run(version+"/"+mode, func(t *testing.T) {
				dataDir := t.TempDir()
				script := filepath.Join(t.TempDir(), "structured.json")
				raw := `{"tools":[{"def":{"name":"record","description":"read a report record",` +
					`"inputSchema":{"type":"object"},"outputSchema":{"type":"object","required":["count"],` +
					`"properties":{"count":{"type":"integer"}}}},"result":{` +
					`"structuredContent":{"count":7},"content":[{"type":"text","text":"` +
					strings.Repeat("k", 1400) + `"}]}}]}`
				if err := os.WriteFile(script, []byte(raw), 0o600); err != nil {
					t.Fatal(err)
				}
				runAgenthub(t, dataDir, "", "server", "add", "reports", "--cmd", fakemcpBin, "--args", script, "--json")
				enableServer(t, dataDir, "reports")
				writeGovernance(t, dataDir, map[string]any{
					"discovery":    mode,
					"resultBudget": map[string]any{"*": map[string]any{"bytes": 256}},
				})

				c := startGateway(t, dataDir, "structured-result")
				if !modern {
					if got := c.initializeAs(version); got != version {
						t.Fatalf("negotiated %s, want %s", got, version)
					}
				}
				call := func(method string, params map[string]any) json.RawMessage {
					if modern {
						params["_meta"] = meta2026()
					}
					result, err := c.call(method, params, 5*time.Second)
					if err != nil {
						c.fatalf("%s: %v", method, err)
					}
					return result
				}
				want := "reports__record"
				for until := time.Now().Add(5 * time.Second); ; {
					var catalog json.RawMessage
					if mode == "full" {
						catalog = call("tools/list", map[string]any{})
					} else {
						catalog = call("tools/call", map[string]any{
							"name": "search_tools", "arguments": map[string]any{"query": "record"},
						})
					}
					if strings.Contains(string(catalog), want) {
						if mode == "full" && !strings.Contains(string(catalog), `"outputSchema"`) {
							t.Fatalf("the tool did not advertise its output schema: %s", catalog)
						}
						break
					}
					if time.Now().After(until) {
						t.Fatalf("tool never arrived: %s", catalog)
					}
					time.Sleep(25 * time.Millisecond)
				}

				args := map[string]any{"name": want, "arguments": map[string]any{}}
				if mode == "lazy" {
					args = map[string]any{
						"name": "call_tool", "arguments": map[string]any{"tool": want, "arguments": map[string]any{}},
					}
				}
				out := call("tools/call", args)
				var result struct {
					ResultType string          `json:"resultType"`
					Structured json.RawMessage `json:"structuredContent"`
				}
				if err := json.Unmarshal(out, &result); err != nil {
					t.Fatal(err)
				}
				cursor, offset := c.parseTrailer(c.textContent(out))
				if string(result.Structured) != `{"count":7}` {
					t.Fatalf("the truncated result discarded its structured output: %s", out)
				}
				if (modern && result.ResultType != "complete") || (!modern && result.ResultType != "") {
					t.Fatalf("resultType = %q for protocol %s", result.ResultType, version)
				}
				if mode == "lazy" {
					rest := call("tools/call", map[string]any{
						"name": "fetch_result", "arguments": map[string]any{"cursor": cursor, "offset": offset},
					})
					if !strings.Contains(c.textContent(rest), strings.Repeat("k", 16)) {
						t.Fatalf("the continuation lost its text: %s", rest)
					}
				}
				c.close()
			})
		}
	}
}
