package gateway

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dinstein/agent-hub/internal/calllog"
	"github.com/dinstein/agent-hub/internal/mcp"
	"github.com/dinstein/agent-hub/internal/platform"
	"github.com/dinstein/agent-hub/internal/registry"
	"github.com/dinstein/agent-hub/internal/testutil/fakemcp"
)

// ledgerFDs counts this process's open descriptors under one ledger root. It
// is scoped to the root rather than the process so a test running beside
// others measures only its own gateway.
func ledgerFDs(t *testing.T, resolver *platform.Resolver) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("descriptor accounting needs /proc/self/fd")
	}
	root, err := calllog.DefaultDir(resolver)
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", e.Name()))
		if err == nil && strings.HasPrefix(target, root+string(filepath.Separator)) {
			n++
		}
	}
	return n
}

func waitForRetention(t *testing.T, g *gateway, days int) {
	t.Helper()
	waitFor(t, "calls policy applied", func() bool {
		g.audit.mu.Lock()
		defer g.audit.mu.Unlock()
		return g.audit.store != nil && g.audit.policy.RetentionDays == days
	})
}

// Every calls-policy change that touches storage opens a new store. The one
// it replaces used to be parked until the gateway exited, so a long-lived
// gateway leaked a store — its lock and events descriptors, its frame
// goroutine and its frame queue — per change, for the life of the process.
// With no call in flight the replaced store has nothing left to write and
// must be closed by the swap itself.
func TestCallsPolicyChurnClosesReplacedStores(t *testing.T) {
	resolver := testResolver(t.TempDir())
	seedRegistry(t, resolver, "fake")
	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 1 })
	g, c := startGateway(t, Config{
		ClientID: "audit-churn", Resolver: resolver, Secrets: ledgerSecretResolver(ledgerTestKey()),
		Dial: scriptedDial(map[string]*fakemcp.Script{"fake": fakemcp.Minimal("echo")}),
	})
	c.initialize(mcp.ProtocolVersion, mcp.ClientCapabilities{})
	waitForTools(t, c, "fake__echo")
	waitForRetention(t, g, 1)

	call := func() {
		t.Helper()
		resp := c.call(mcp.MethodToolsCall, mcp.CallToolParams{Name: "fake__echo", Arguments: []byte(`{}`)})
		if resp.Error != nil {
			t.Fatal(resp.Error)
		}
	}
	// One recorded call opens the day's events file, so the baseline holds
	// everything a store in use holds.
	call()
	fds, goroutines := ledgerFDs(t, resolver), runtime.NumGoroutine()

	const changes = 20
	for i := 2; i < 2+changes; i++ {
		setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = i })
		waitForRetention(t, g, i)
		call()
	}

	if got := ledgerFDs(t, resolver); got > fds {
		t.Errorf("ledger descriptors grew from %d to %d over %d policy changes", fds, got, changes)
	}
	// Goroutines are process-wide, so allow for unrelated ones coming and
	// going; a leak is one per change and cannot hide under this margin.
	if got := runtime.NumGoroutine(); got > goroutines+changes/2 {
		t.Errorf("goroutines grew from %d to %d over %d policy changes", goroutines, got, changes)
	}
}

// The other half of the rule: a store a call is still running under stays
// open until that call has written its finish, and closes then.
func TestRetiredStoreOutlivesItsInFlightSpan(t *testing.T) {
	resolver := testResolver(t.TempDir())
	seedRegistry(t, resolver, "hang")
	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 1 })
	script := fakemcp.Minimal("stuck").With(fakemcp.NeverRespond(mcp.MethodToolsCall))
	g, c := startGateway(t, Config{
		ClientID: "audit-retire-inflight", Resolver: resolver, Secrets: ledgerSecretResolver(ledgerTestKey()),
		Dial: scriptedDial(map[string]*fakemcp.Script{"hang": script}),
	})
	c.initialize(mcp.ProtocolVersion, mcp.ClientCapabilities{})
	waitForTools(t, c, "hang__stuck")
	waitForRetention(t, g, 1)
	g.audit.mu.Lock()
	first := g.audit.store
	g.audit.mu.Unlock()

	id := c.send(mcp.MethodToolsCall, mcp.CallToolParams{Name: "hang__stuck", Arguments: []byte(`{}`)})
	waitFor(t, "call in flight", func() bool { return g.inflightLen() == 1 })

	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 2 })
	waitForRetention(t, g, 2)
	// probe is a record no tools/call reader selects; whether the store
	// takes it is the test of whether the store is still open.
	probe := calllog.Event{Kind: calllog.EventReceived, CallID: "probe", Method: "probe"}
	if err := first.Append(probe); err != nil {
		t.Fatalf("the store a call is running under closed under it: %v", err)
	}

	c.notify(mcp.NotificationCancelled, mcp.CancelledParams{RequestID: id, Reason: "test"})
	waitFor(t, "call cancelled", func() bool { return g.inflightLen() == 0 })
	waitFor(t, "retired store closed after its last span", func() bool { return first.Append(probe) != nil })
	finished := eventKind(t, toolCalls(readLedgerEvents(t, resolver)), calllog.EventFinished)
	if finished.Outcome != "cancelled" {
		t.Fatalf("finish = %+v", finished)
	}
}
