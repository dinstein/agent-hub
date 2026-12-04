package e2e_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestModernHTTPRetriesExplicitVersionRejection(t *testing.T) {
	for _, shared := range []bool{true, false} {
		name := "no shared modern version"
		if shared {
			name = "shared modern version"
		}
		t.Run(name, func(t *testing.T) {
			const version = "2026-07-28"
			var mu sync.Mutex
			seen := make(map[string][]string)
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req rpcMsg
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				seen[req.Method] = append(seen[req.Method], string(req.ID))
				first := len(seen[req.Method]) == 1
				mu.Unlock()
				var params struct {
					Name string `json:"name"`
					Meta struct {
						Version string `json:"io.modelcontextprotocol/protocolVersion"`
					} `json:"_meta"`
				}
				if err := json.Unmarshal(req.Params, &params); err != nil || params.Meta.Version != version ||
					r.Header.Get("MCP-Protocol-Version") != version || r.Header.Get("Mcp-Method") != req.Method {
					t.Errorf("invalid modern request: headers=%v params=%s", r.Header, req.Params)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if first && (req.Method == "server/discover" || req.Method == "tools/call") {
					supported := []string{"2025-11-25"}
					if shared {
						supported = append(supported, version)
					}
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"jsonrpc": "2.0", "id": req.ID,
						"error": map[string]any{"code": -32022, "message": "select an advertised revision",
							"data": map[string]any{"supported": supported, "requested": version}},
					})
					return
				}
				answer := rpcMsg{JSONRPC: "2.0", ID: req.ID}
				switch req.Method {
				case "server/discover":
					answer.Result = json.RawMessage(`{"resultType":"complete","supportedVersions":["2026-07-28"],"capabilities":{"tools":{}},"ttlMs":0,"cacheScope":"private"}`)
				case "tools/list":
					answer.Result = json.RawMessage(`{"resultType":"complete","tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`)
				case "tools/call":
					if r.Header.Get("Mcp-Name") != "echo" || params.Name != "echo" || !strings.Contains(string(req.Params), "same-arguments") {
						t.Errorf("tool retry changed its headers or body: %v %s", r.Header, req.Params)
					}
					answer.Result = json.RawMessage(`{"resultType":"complete","content":[{"type":"text","text":"accepted after version retry"}]}`)
				default:
					t.Errorf("unexpected request %s", req.Method)
					answer.Error = &rpcError{Code: -32601, Message: "unexpected method"}
				}
				_ = json.NewEncoder(w).Encode(answer)
			}))
			defer fixture.Close()

			dataDir := t.TempDir()
			runAgenthub(t, dataDir, "", "server", "add", "modern", "--url", fixture.URL, "--local", "--json")
			code, out := runAgenthubExit(t, dataDir, "", "server", "test", "modern", "--tool", "echo",
				"--args", `{"marker":"same-arguments"}`, "--json")
			mu.Lock()
			defer mu.Unlock()
			if len(seen["initialize"]) != 0 {
				t.Fatalf("recognized modern error reached initialize: %v", seen)
			}
			if !shared {
				if code == 0 || len(seen["server/discover"]) != 1 || !strings.Contains(out, "select an advertised revision") {
					t.Fatalf("no common modern version: exit %d, transcript %v, %s", code, seen, out)
				}
				return
			}
			if code != 0 || !strings.Contains(out, "accepted after version retry") {
				t.Fatalf("modern request did not recover: %s", out)
			}
			for _, method := range []string{"server/discover", "tools/call"} {
				if ids := seen[method]; len(ids) != 2 || ids[0] == ids[1] {
					t.Errorf("%s IDs = %v, expected two distinct IDs", method, ids)
				}
			}
		})
	}
}
