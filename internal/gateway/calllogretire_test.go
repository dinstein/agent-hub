package gateway

import (
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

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
	// The hook never blocks here; it only reports when the close ran, which
	// is what the test waits on — probing the store while a background close
	// zeroes its key would be a race of the test's own making.
	b := installBlockingClose(t, g)
	b.release()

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
	if len(b.entered) != 0 {
		t.Fatal("a store with a span in flight was handed off for closing")
	}

	c.notify(mcp.NotificationCancelled, mcp.CancelledParams{RequestID: id, Reason: "test"})
	waitFor(t, "call cancelled", func() bool { return g.inflightLen() == 0 })
	if got := b.next(t, b.closed, "closed after its last span"); got != first {
		t.Fatal("a different store was closed")
	}
	if err := first.Append(probe); err == nil {
		t.Fatal("the retired store still accepts writes after its last span finished")
	}
	finished := eventKind(t, toolCalls(readLedgerEvents(t, resolver)), calllog.EventFinished)
	if finished.Outcome != "cancelled" {
		t.Fatalf("finish = %+v", finished)
	}
}

// blockingClose replaces the manager's retired-store close with one that
// reports each store it is handed and then waits for unblock before closing
// it, so a test can hold a retired store's close open for as long as it likes.
type blockingClose struct {
	entered chan *calllog.Store
	closed  chan *calllog.Store
	unblock chan struct{}
	once    sync.Once
}

// release lets every close through, now and from then on. It also runs at
// cleanup, so a regression that waits on a close fails its assertion instead
// of hanging the gateway's shutdown.
func (b *blockingClose) release() { b.once.Do(func() { close(b.unblock) }) }

func installBlockingClose(t *testing.T, g *gateway) *blockingClose {
	b := &blockingClose{
		entered: make(chan *calllog.Store, 16),
		closed:  make(chan *calllog.Store, 16),
		unblock: make(chan struct{}),
	}
	g.audit.mu.Lock()
	g.audit.closeStore = func(s *calllog.Store) error {
		b.entered <- s
		<-b.unblock
		err := s.Close()
		b.closed <- s
		return err
	}
	g.audit.mu.Unlock()
	t.Cleanup(b.release)
	return b
}

func (b *blockingClose) next(t *testing.T, ch chan *calllog.Store, what string) *calllog.Store {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(testTimeout):
		t.Fatalf("timed out waiting for a retired store to be %s", what)
		return nil
	}
}

// retireClosers counts goroutines closing a retired store, process-wide.
func retireClosers(t *testing.T) int {
	t.Helper()
	var b strings.Builder
	if err := pprof.Lookup("goroutine").WriteTo(&b, 2); err != nil {
		t.Fatal(err)
	}
	return strings.Count(b.String(), "(*ledgerManager).retireLocked.func")
}

// The last span of a retired store used to close it on its own stack, inside
// ledgerFinishResponse — before reply wrote the response. Store.Close drains
// the frame queue and fsyncs every file, so a slow disk under a ledger nobody
// used any more held back a call that had already finished. The response now
// goes out while that close is still blocked.
func TestRetiredStoreCloseDoesNotDelayTheResponse(t *testing.T) {
	resolver := testResolver(t.TempDir())
	seedRegistry(t, resolver, "slow")
	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 1 })
	script := fakemcp.Minimal("work").With(fakemcp.SlowResponse(mcp.MethodToolsCall, 300*time.Millisecond))
	g, c := startGateway(t, Config{
		ClientID: "audit-retire-reply", Resolver: resolver, Secrets: ledgerSecretResolver(ledgerTestKey()),
		Dial: scriptedDial(map[string]*fakemcp.Script{"slow": script}),
	})
	c.initialize(mcp.ProtocolVersion, mcp.ClientCapabilities{})
	waitForTools(t, c, "slow__work")
	waitForRetention(t, g, 1)
	g.audit.mu.Lock()
	first := g.audit.store
	g.audit.mu.Unlock()
	b := installBlockingClose(t, g)

	id := c.send(mcp.MethodToolsCall, mcp.CallToolParams{Name: "slow__work", Arguments: []byte(`{}`)})
	waitFor(t, "call in flight", func() bool { return g.inflightLen() == 1 })
	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 2 })
	waitForRetention(t, g, 2)

	if got := b.next(t, b.entered, "handed off"); got != first {
		t.Fatal("the close handed off was not the retired store's")
	}
	// The close is blocked now, and the response must not be.
	resp := c.waitResponse(id, testTimeout)
	if resp == nil {
		t.Fatal("the response waited on the retired store's close")
	}
	if resp.Error != nil {
		t.Fatal(resp.Error)
	}

	b.release()
	if got := b.next(t, b.closed, "closed"); got != first {
		t.Fatal("a different store was closed")
	}
	if err := first.Append(calllog.Event{Kind: calllog.EventReceived, CallID: "probe", Method: "probe"}); err == nil {
		t.Fatal("the retired store still accepts writes after its close ran")
	}
	finished := eventKind(t, toolCalls(readLedgerEvents(t, resolver)), calllog.EventFinished)
	if finished.Outcome != "success" {
		t.Fatalf("finish = %+v", finished)
	}
	waitFor(t, "retired-store closers to exit", func() bool { return retireClosers(t) == 0 })
}

// A reload with no call in flight closes the store it replaces at once — and
// used to do it on the reload's own stack, so governance stopped applying
// while one old ledger synced. Gateway shutdown still waits for every close
// handed off, so none is abandoned half-done.
func TestRetiredStoreCloseDoesNotBlockTheReload(t *testing.T) {
	resolver := testResolver(t.TempDir())
	seedRegistry(t, resolver, "fake")
	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 1 })
	g, c := startGateway(t, Config{
		ClientID: "audit-retire-reload", Resolver: resolver, Secrets: ledgerSecretResolver(ledgerTestKey()),
		Dial: scriptedDial(map[string]*fakemcp.Script{"fake": fakemcp.Minimal("echo")}),
	})
	c.initialize(mcp.ProtocolVersion, mcp.ClientCapabilities{})
	waitForTools(t, c, "fake__echo")
	waitForRetention(t, g, 1)
	b := installBlockingClose(t, g)

	// Both reloads apply while every close they handed off is blocked.
	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 2 })
	waitForRetention(t, g, 2)
	setCallsPolicy(t, resolver, func(p *registry.CallsPolicy) { p.RetentionDays = 3 })
	waitForRetention(t, g, 3)
	retired := map[*calllog.Store]bool{b.next(t, b.entered, "handed off"): true, b.next(t, b.entered, "handed off"): true}
	if len(retired) != 2 {
		t.Fatal("two reloads did not hand off two distinct stores")
	}

	// Shutdown waits for the handed-off closes rather than returning
	// around them.
	done := make(chan error, 1)
	go func() { done <- g.audit.close() }()
	select {
	case err := <-done:
		t.Fatalf("ledger shutdown returned (%v) while retired stores were still closing", err)
	case <-time.After(100 * time.Millisecond):
	}
	b.release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(testTimeout):
		t.Fatal("ledger shutdown did not return after the closes were released")
	}
	for range 2 {
		delete(retired, b.next(t, b.closed, "closed"))
	}
	if len(retired) != 0 {
		t.Fatal("a handed-off store was never closed")
	}
	if n := retireClosers(t); n != 0 {
		t.Fatalf("%d retired-store closers outlived the ledger's shutdown", n)
	}
}
