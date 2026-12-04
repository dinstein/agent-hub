package e2e_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// The endpoint event and all responses travel over GET. Only the JSON-RPC
// messages on the server-provided POST endpoint use modern request metadata.
func TestLegacySSEDownstreamProtocolSelection(t *testing.T) {
	for _, tc := range []struct {
		name            string
		offered         []string
		wantVersion     string
		wantInitialized bool
	}{
		{"legacy", nil, "2025-11-25", true},
		{"modern only", []string{"2026-07-28"}, "2026-07-28", false},
		{"dual era", []string{"2026-07-28", "2025-06-18"}, "2025-06-18", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := make(chan rpcMsg, 6)
			methods := make(chan string, 6)
			mux := http.NewServeMux()
			mux.HandleFunc("GET /sse", func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if _, err := fmt.Fprint(w, "event: endpoint\ndata: /messages\n\n"); err != nil {
					t.Error(err)
					return
				}
				flusher := http.NewResponseController(w)
				if err := flusher.Flush(); err != nil {
					t.Error(err)
					return
				}
				for {
					select {
					case <-r.Context().Done():
						return
					case msg := <-replies:
						data, err := json.Marshal(msg)
						if err != nil {
							t.Error(err)
							return
						}
						if _, err := fmt.Fprintf(w, "event: message\ndata: %s\n\n", data); err != nil {
							return
						}
						if flusher.Flush() != nil {
							return
						}
					}
				}
			})
			mux.HandleFunc("POST /messages", func(w http.ResponseWriter, r *http.Request) {
				var req rpcMsg
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				select {
				case methods <- req.Method:
				default:
					t.Error("too many requests to the fixture")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reply := rpcMsg{JSONRPC: "2.0", ID: req.ID}
				switch req.Method {
				case "server/discover":
					if tc.offered == nil {
						reply.Error = &rpcError{Code: -32601, Message: "unknown method"}
					} else {
						reply.Result, _ = json.Marshal(map[string]any{
							"supportedVersions": tc.offered,
							"capabilities":      map[string]any{"tools": map[string]any{}},
						})
					}
				case "initialize":
					var params struct {
						Version string `json:"protocolVersion"`
					}
					if err := json.Unmarshal(req.Params, &params); err != nil {
						t.Error(err)
					}
					if !tc.wantInitialized || params.Version != tc.wantVersion {
						t.Errorf("initialize offered %q, fixture expects %q", params.Version, tc.wantVersion)
					}
					reply.Result = json.RawMessage(fmt.Sprintf(
						`{"protocolVersion":%q,"capabilities":{"tools":{}},"serverInfo":{"name":"sse-fixture","version":"1"}}`, tc.wantVersion))
				case "notifications/initialized":
					w.WriteHeader(http.StatusAccepted)
					return
				case "tools/list", "tools/call":
					var params struct {
						Meta map[string]json.RawMessage `json:"_meta"`
					}
					if len(req.Params) > 0 {
						if err := json.Unmarshal(req.Params, &params); err != nil {
							t.Error(err)
						}
					}
					if tc.wantInitialized && params.Meta != nil {
						t.Errorf("legacy %s carried modern metadata: %s", req.Method, req.Params)
					}
					if !tc.wantInitialized && (string(params.Meta["io.modelcontextprotocol/protocolVersion"]) != `"2026-07-28"` ||
						string(params.Meta["io.modelcontextprotocol/clientCapabilities"]) != "{}") {
						t.Errorf("modern %s omitted required metadata: %s", req.Method, req.Params)
						reply.Error = &rpcError{Code: -32602, Message: "missing modern metadata"}
						break
					}
					reply.Result = json.RawMessage(`{"tools":[{"name":"echo","inputSchema":{"type":"object"}}]}`)
					if req.Method == "tools/call" {
						reply.Result = json.RawMessage(`{"content":[{"type":"text","text":"fixture echo"}]}`)
					}
				default:
					t.Errorf("unexpected method %q", req.Method)
					reply.Error = &rpcError{Code: -32601, Message: "unknown method"}
				}
				replies <- reply
				w.WriteHeader(http.StatusAccepted)
			})
			server := httptest.NewServer(mux)
			t.Cleanup(server.Close)

			dataDir := t.TempDir()
			runAgenthub(t, dataDir, "", "server", "add", "hybrid",
				"--url", server.URL+"/sse", "--local", "--transport", "sse", "--json")
			out, _ := runAgenthub(t, dataDir, "", "server", "test", "hybrid",
				"--tool", "echo", "--args", "{}", "--timeout", "6s", "--json")
			var result struct {
				Version string `json:"protocolVersion"`
				Call    struct {
					Text    string `json:"text"`
					IsError bool   `json:"isError"`
				} `json:"call"`
			}
			if err := json.Unmarshal(lastEnvelope(t, out).Data, &result); err != nil {
				t.Fatal(err)
			}
			if result.Version != tc.wantVersion || result.Call.IsError || strings.TrimSpace(result.Call.Text) != "fixture echo" {
				t.Fatalf("unexpected CLI result: %s", out)
			}
			want := []string{"server/discover"}
			if tc.wantInitialized {
				want = append(want, "initialize", "notifications/initialized")
			}
			want = append(want, "tools/list", "tools/call")
			got := make([]string, 0, len(want))
			for len(methods) > 0 {
				got = append(got, <-methods)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("methods = %v, want %v", got, want)
			}
		})
	}
}
