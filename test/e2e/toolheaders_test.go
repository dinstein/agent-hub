package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestIncomingHTTPArgumentHeaders(t *testing.T) {
	dataDir, socket, env := sandbox(t)
	script := filepath.Join(t.TempDir(), "header-tool.json")
	raw := `{"tools":[{"def":{"name":"region","inputSchema":{"type":"object","properties":{"zone":` +
		`{"type":"integer","x-mcp-header":"Zone"}}}}}]}`
	if err := os.WriteFile(script, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	runAgenthubEnv(t, env, "", "server", "add", "headers", "--cmd", fakemcpBin, "--args", script, "--json")
	runAgenthubEnv(t, env, "", "server", "enable", "headers", "--no-probe")
	runAgenthubEnv(t, env, "", "config", "set", "discovery", "full")
	token := mintToken(t, env, "argument-headers", "--tier", "destructive")
	c := &httpPlaneClient{t: t, url: startHTTPDaemon(t, dataDir, socket, env), token: token}
	c.waitReady(30 * time.Second)
	c.waitForTool("headers__region", 30*time.Second)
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
