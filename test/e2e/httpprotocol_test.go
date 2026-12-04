package e2e_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHTTPToolResultsUseTheRequestProtocol(t *testing.T) {
	dataDir, socket, env := sandbox(t)
	runAgenthubEnv(t, env, "", "server", "add", "fake", "--cmd", fakemcpBin, "--json")
	enableServer(t, dataDir, "fake")
	token := mintToken(t, env, "mixed-http", "--tier", "destructive")
	c := &httpPlaneClient{t: t, url: startHTTPDaemon(t, dataDir, socket, env), token: token}
	c.waitReady(30 * time.Second)
	c.waitForTool("fake__echo", 30*time.Second)
	checkLegacy := func(method string, params map[string]any) {
		t.Helper()
		raw, rpcErr := c.rpc(method, params)
		if rpcErr != nil {
			t.Fatalf("legacy %s: %v", method, rpcErr)
		}
		var result map[string]json.RawMessage
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatalf("legacy %s result: %v", method, err)
		}
		for _, key := range []string{"resultType", "ttlMs", "cacheScope"} {
			if _, ok := result[key]; ok {
				t.Errorf("legacy %s gained %q: %s", method, key, raw)
			}
		}
	}
	checkModern := func(method string, params map[string]any, name string) {
		t.Helper()
		params["_meta"] = meta2026()
		modern, err := json.Marshal(map[string]any{
			"jsonrpc": "2.0", "id": 50, "method": method, "params": params,
		})
		if err != nil {
			t.Fatal(err)
		}
		status, _, raw := c.doWith(http.MethodPost, modern, map[string]string{
			"Mcp-Method": method, "Mcp-Name": name, "MCP-Protocol-Version": "2026-07-28", "Mcp-Session-Id": "",
		})
		if status != http.StatusOK || !strings.Contains(string(raw), `"resultType":"complete"`) {
			t.Fatalf("modern %s: HTTP %d %s", method, status, raw)
		}
	}
	checkLegacy("tools/list", map[string]any{})
	checkModern("tools/list", map[string]any{}, "")
	checkLegacy("tools/list", map[string]any{})
	toolArgs := func() map[string]any {
		return map[string]any{"name": "fake__echo", "arguments": map[string]any{"marker": "mixed-http"}}
	}
	checkLegacy("tools/call", toolArgs())
	checkModern("tools/call", toolArgs(), "fake__echo")
	checkLegacy("tools/call", toolArgs())
}
