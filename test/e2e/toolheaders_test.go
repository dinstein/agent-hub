package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDownstreamHTTPArgumentHeaders(t *testing.T) {
	for _, version := range []string{"2025-11-25", "2026-07-28"} {
		t.Run(version, func(t *testing.T) {
			const tools = `{"tools":[
				{"name":"headers","inputSchema":{"type":"object","properties":{"region":{"type":"string","x-mcp-header":"Region"},"location":{"type":"object","properties":{"zone":{"type":"integer","x-mcp-header":"Zone"}}}}}},
				{"name":"invalid","inputSchema":{"type":"object","properties":{"value":{"type":"number","x-mcp-header":"Value"}}}}
			]}`
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost {
					w.WriteHeader(http.StatusMethodNotAllowed)
					return
				}
				var req rpcMsg
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reply := rpcMsg{JSONRPC: "2.0", ID: req.ID}
				status := http.StatusOK
				switch req.Method {
				case "server/discover":
					if version == "2025-11-25" {
						reply.Error = &rpcError{Code: -32601, Message: "legacy"}
					} else {
						reply.Result = json.RawMessage(`{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"ttlMs":0,"cacheScope":"private"}`)
					}
				case "initialize":
					reply.Result = json.RawMessage(`{"protocolVersion":"2025-11-25","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}`)
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
					return
				case "tools/list":
					reply.Result = json.RawMessage(tools)
				case "tools/call":
					region := r.Header.Get("Mcp-Param-Region")
					zone := r.Header.Get("Mcp-Param-Zone")
					if (version == "2026-07-28" && (region != "us-east-1" || zone != "7")) ||
						(version == "2025-11-25" && (region != "" || zone != "")) {
						status = http.StatusBadRequest
						reply.Error = &rpcError{Code: -32020, Message: "incorrect mirrored headers"}
					} else {
						reply.Result = json.RawMessage(`{"content":[{"type":"text","text":"headers accepted"}]}`)
					}
				default:
					status = http.StatusNotFound
					reply.Error = &rpcError{Code: -32601, Message: "unknown method"}
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				if err := json.NewEncoder(w).Encode(reply); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(fixture.Close)
			dataDir := t.TempDir()
			runAgenthub(t, dataDir, "", "server", "add", "headers", "--url", fixture.URL, "--local", "--json")
			out, _ := runAgenthub(t, dataDir, "", "server", "test", "headers",
				"--tool", "headers", "--args", `{"region":"us-east-1","location":{"zone":7.0}}`, "--json")
			var result struct {
				Version string   `json:"protocolVersion"`
				Tools   []string `json:"tools"`
				Call    struct {
					Text    string `json:"text"`
					IsError bool   `json:"isError"`
				} `json:"call"`
			}
			if err := json.Unmarshal(lastEnvelope(t, out).Data, &result); err != nil {
				t.Fatal(err)
			}
			if result.Version != version || len(result.Tools) == 0 || result.Tools[0] != "headers" ||
				result.Call.IsError || !strings.Contains(result.Call.Text, "headers accepted") {
				t.Fatalf("tool call or negotiation failed: %s", out)
			}
			wantTools := 2
			if version == "2026-07-28" {
				wantTools = 1
			}
			if len(result.Tools) != wantTools {
				t.Fatalf("catalog has %v, expected %d tools on %s", result.Tools, wantTools, version)
			}
			enableServer(t, dataDir, "headers")
			arguments := map[string]any{"region": "us-east-1", "location": map[string]any{"zone": 7}}
			for _, mode := range []string{"full", "lazy"} {
				runAgenthub(t, dataDir, "", "config", "set", "discovery", mode)
				c := startGateway(t, dataDir, "header-client-"+mode)
				c.initialize()
				name := "headers__headers"
				callArgs := arguments
				if mode == "lazy" {
					c.waitForSearchHit("headers", name, 15*time.Second)
					callArgs = map[string]any{"tool": name, "arguments": arguments}
					name = "call_tool"
				} else {
					c.waitForTool(name, 15*time.Second)
				}
				if got := c.textContent(c.callTool(name, callArgs, 10*time.Second)); !strings.Contains(got, "headers accepted") {
					t.Fatalf("%s mode tool result: %s", mode, got)
				}
				c.close()
			}
		})
	}
}

func startHTTPArgumentHeaderFixture(t *testing.T, discovery string) *httpPlaneClient {
	t.Helper()
	dataDir, socket, env := sandbox(t)
	script := filepath.Join(t.TempDir(), "header-tool.json")
	raw := `{"tools":[{"def":{"name":"region","inputSchema":{"type":"object","properties":{"zone":` +
		`{"type":"integer","x-mcp-header":"Zone"}}}}},` +
		`{"def":{"name":"invalid","inputSchema":{"type":"object","properties":{"zone":` +
		`{"type":"number","x-mcp-header":"Zone"}}}}}]}`
	if err := os.WriteFile(script, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	runAgenthubEnv(t, env, "", "server", "add", "headers", "--cmd", fakemcpBin, "--args", script, "--json")
	runAgenthubEnv(t, env, "", "server", "enable", "headers", "--no-probe")
	runAgenthubEnv(t, env, "", "config", "set", "discovery", discovery)
	token := mintToken(t, env, "argument-headers", "--tier", "destructive")
	c := &httpPlaneClient{t: t, url: startHTTPDaemon(t, dataDir, socket, env), token: token}
	c.waitReady(30 * time.Second)
	return c
}

func TestIncomingHTTPArgumentHeaders(t *testing.T) {
	c := startHTTPArgumentHeaderFixture(t, "full")
	c.waitForTool("headers__region", 30*time.Second)
	t.Run("catalog", func(t *testing.T) {
		if names := c.listTools(); !slices.Contains(names, "headers__invalid") {
			t.Fatalf("legacy HTTP catalog lost the tool: %v", names)
		}
		raw, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 21, "method": "tools/list", "params": map[string]any{"_meta": meta2026()},
		})
		if err != nil {
			t.Fatal(err)
		}
		status, _, body := c.doWith(http.MethodPost, raw, map[string]string{
			"Mcp-Method": "tools/list", "MCP-Protocol-Version": "2026-07-28", "Mcp-Session-Id": "",
		})
		if status != http.StatusOK || !strings.Contains(string(body), `"name":"headers__region"`) ||
			strings.Contains(string(body), `"name":"headers__invalid"`) {
			t.Fatalf("unexpected modern HTTP catalog, HTTP %d: %s", status, body)
		}

		// Exercise both bindings on the same credential after the modern
		// surface populated its cache.
		if names := c.listTools(); !slices.Contains(names, "headers__invalid") {
			t.Fatalf("legacy HTTP catalog used the modern filter: %v", names)
		}
		result, rpcErr := c.rpc("tools/call", map[string]any{
			"name": "headers__invalid", "arguments": map[string]any{"zone": 3.5},
		})
		if rpcErr != nil || !strings.Contains(string(result), "3.5") {
			t.Fatalf("legacy call to headers__invalid: %s, %v", result, rpcErr)
		}

		raw, err = json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 23, "method": "tools/call",
			"params": map[string]any{"name": "headers__invalid", "_meta": meta2026()},
		})
		if err != nil {
			t.Fatal(err)
		}
		_, _, body = c.doWith(http.MethodPost, raw, map[string]string{
			"Mcp-Method": "tools/call", "Mcp-Name": "headers__invalid",
			"MCP-Protocol-Version": "2026-07-28", "Mcp-Session-Id": "",
		})
		if rpcErr := rpcErrorOf(t, body); rpcErr.Code != -32602 {
			t.Fatalf("modern call to the unlisted tool: %s", body)
		}
	})
	for _, tc := range []struct {
		name, header string
		modern, ok   bool
	}{
		{"legacy", "", false, true},
		{"matching", "7", true, true},
		{"numerically equivalent", "7.0", true, true},
		{"mismatch", "6", true, false},
		{"missing", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"name": "headers__region", "arguments": map[string]any{"zone": 7}}
			headers := map[string]string{}
			if tc.modern {
				params["_meta"] = meta2026()
				headers = map[string]string{
					"Mcp-Method": "tools/call", "Mcp-Name": "headers__region",
					"MCP-Protocol-Version": "2026-07-28", "Mcp-Session-Id": "",
				}
			}
			if tc.header != "" {
				headers["Mcp-Param-Zone"] = tc.header
			}
			raw, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 22, "method": "tools/call", "params": params})
			if err != nil {
				t.Fatal(err)
			}
			status, _, body := c.doWith(http.MethodPost, raw, headers)
			if tc.ok {
				if status != http.StatusOK || !strings.Contains(string(body), "zone") {
					t.Fatalf("successful call answered HTTP %d: %s", status, body)
				}
			} else if status != http.StatusBadRequest || rpcErrorOf(t, body).Code != -32020 {
				t.Fatalf("bad argument header answered HTTP %d: %s", status, body)
			}
		})
	}
}

func TestInvalidHTTPArgumentHeaderIsHiddenInLazyDiscovery(t *testing.T) {
	c := startHTTPArgumentHeaderFixture(t, "lazy")
	call := func(tool string, modern bool) string {
		t.Helper()
		args := map[string]any{"tool": tool, "arguments": map[string]any{"zone": 7}}
		if !modern {
			result, err := c.rpc("tools/call", map[string]any{"name": "call_tool", "arguments": args})
			if err != nil {
				if err.Code == 1001 { // servers still connecting
					return ""
				}
				t.Fatalf("legacy call_tool %s: %v", tool, err)
			}
			return string(result)
		}
		raw, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 24, "method": "tools/call",
			"params": map[string]any{"name": "call_tool", "arguments": args, "_meta": meta2026()},
		})
		if err != nil {
			t.Fatal(err)
		}
		status, _, body := c.doWith(http.MethodPost, raw, map[string]string{
			"Mcp-Method": "tools/call", "Mcp-Name": "call_tool",
			"MCP-Protocol-Version": "2026-07-28", "Mcp-Session-Id": "",
		})
		if status != http.StatusOK {
			t.Fatalf("modern call_tool %s answered HTTP %d: %s", tool, status, body)
		}
		return string(body)
	}

	c.waitForTool("call_tool", 30*time.Second)
	// A successful legacy call proves the lazy lookup is backed by a live
	// catalog. Poll because the meta-tool is visible before the child starts.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if result := call("headers__invalid", false); strings.Contains(result, "zone") {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("legacy call_tool did not reach the stdio tool: %s", result)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if result := call("headers__region", true); !strings.Contains(result, "zone") {
		t.Fatalf("modern call_tool did not reach the valid stdio tool: %s", result)
	}
	if result := call("headers__invalid", true); !strings.Contains(result, "no tool named") {
		t.Fatalf("modern call_tool reached the hidden stdio tool: %s", result)
	}
}
