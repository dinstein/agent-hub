package gateway

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dinstein/agent-hub/internal/calllog"
	"github.com/dinstein/agent-hub/internal/downstream"
	"github.com/dinstein/agent-hub/internal/mcp"
	"github.com/dinstein/agent-hub/internal/pipeline"
	"github.com/dinstein/agent-hub/internal/registry"
	"github.com/dinstein/agent-hub/internal/router"
	"github.com/dinstein/agent-hub/internal/secrets"
)

const ledgerTextBound = 1024

// ledgerManager owns the gateway's current ledger store and the in-flight
// spans keyed by upstream request id. Reconfiguration never closes the old
// store while a span still holds it: a call that began under that policy
// must finish into the same ledger even if audit is disabled or rotated while
// it runs.
//
// It closes it as soon as nothing does. Every span holds a reference on its
// store, taken under mu in the same critical section that reads m.store, so
// a swap can never see zero references on a store a call is about to write
// to. A store swapped out with no references is closed by swap; one swapped
// out with references waits in retired and is closed by the release that
// drops the last of them. Before this, retired was only emptied at gateway
// exit, and every calls-policy change leaked a store — two descriptors, a
// goroutine and its frame queue — for the life of the process.
//
// "Closed by" means handed to a goroutine that closes it, never closed on the
// caller's stack. Store.Close drains the frame queue and fsyncs every open
// file, and the two callers are the last span's finish — which runs before
// reply writes the response upstream — and a governance reload. Neither may
// wait on a slow disk under a store nobody uses any more: the call has
// already run and its finish is already written. close() waits for every
// such goroutine, so a store handed off is closed before the gateway's exit
// returns, exactly as the current store is.
//
// Failure direction: toward keeping a store open. A span that never finishes
// (a request the client never gets an answer to) pins its store until the
// gateway exits, which is the old behaviour for that one store and costs
// nothing else. The other direction — closing a store a span still writes
// to — would turn the span's finish record into ErrClosed, losing the one
// line that says how the call ended.
//
// Frames are deliberately NOT counted. They follow the sink, which swap moves
// to the new store before the old one can close, and a frame that races the
// move into a store that has just closed is dropped and counted by the
// store's frame half: the fail-open trade every frame already makes.
type ledgerManager struct {
	mu     sync.Mutex
	policy registry.ResolvedCallsPolicy
	store  *calllog.Store
	// unavailable is why there is no store, remembered so a policy that
	// cannot be applied is not re-attempted on every snapshot. Nothing reads
	// it to decide anything: it stopped being able to refuse a call when the
	// ledger stopped having a permission role.
	unavailable error
	// refs counts the spans (and the ledgerBegin in progress) holding each
	// store. A store is absent rather than zero once nothing holds it.
	refs map[*calllog.Store]int
	// retired holds stores swapped out while a span still held them.
	retired map[*calllog.Store]struct{}
	spans   map[string]*ledgerSpan

	log *slog.Logger
	// closeStore closes a retired store off the caller's path. It is
	// (*calllog.Store).Close; tests replace it, under mu, to make a close
	// block.
	closeStore func(*calllog.Store) error
	// closing counts the retired-store closes in progress; close() waits
	// for it. shut is set by close() under mu, after which nothing is added.
	closing sync.WaitGroup
	shut    bool
}

type ledgerSpan struct {
	store   *calllog.Store
	policy  registry.ResolvedCallsPolicy
	started time.Time
	common  calllog.Event

	route    router.Route
	provider string
	gate     string
	code     string
}

func newLedgerManager(log *slog.Logger) *ledgerManager {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &ledgerManager{
		refs:       map[*calllog.Store]int{},
		retired:    map[*calllog.Store]struct{}{},
		spans:      map[string]*ledgerSpan{},
		log:        log,
		closeStore: (*calllog.Store).Close,
	}
}

func validateCallsPolicy(p registry.ResolvedCallsPolicy) error {
	if !p.Enabled {
		return nil
	}
	if p.Durability != "sync" && p.Durability != "write" {
		return fmt.Errorf("unknown durability %q", p.Durability)
	}
	switch p.ResultMode {
	case "none", "errors", "truncated", "full":
	default:
		return fmt.Errorf("unknown result mode %q", p.ResultMode)
	}
	if p.ResultBytes <= 0 || p.ResultBytes > calllog.MaxPayloadBytes {
		return fmt.Errorf("resultBytes %d is outside 1..%d", p.ResultBytes, calllog.MaxPayloadBytes)
	}
	if p.RetentionDays <= 0 || p.MaxBytes <= 0 || p.MinFreeBytes <= 0 {
		return errors.New("retentionDays, maxBytes and minFreeBytes must be positive")
	}
	if p.KeyID == "" {
		return errors.New("encryption key id is empty")
	}
	return nil
}

// syncAudit applies the current governance policy. Failure marks the ledger
// unavailable and leaves the gateway serving: calls run, and what they did is
// not written down until a valid policy is applied. The Error log is the
// whole of the report, which is why every one of the returns below makes it.
func (g *gateway) syncAudit() {
	if g.audit == nil {
		return
	}
	p := registry.ResolvedCallsPolicy{}
	if snap := g.snap.Load(); snap != nil {
		p = snap.Governance.V.ResolvedCalls()
	}

	g.audit.mu.Lock()
	if p == g.audit.policy && (g.audit.store != nil || g.audit.unavailable != nil || !p.Enabled) {
		g.audit.mu.Unlock()
		return
	}
	g.audit.mu.Unlock()

	if !p.Enabled {
		// Metadata without evidence: no key and no payloads. This is the
		// ordinary state of an installation, and before it existed that state
		// recorded NOTHING — a hub whose ledger was switched off could not say
		// what any client had ever called.
		g.openMetadataOnly(p)
		return
	}
	if err := validateCallsPolicy(p); err != nil {
		g.unrecorded(p, fmt.Errorf("invalid audit policy: %w", err))
		return
	}
	// Result capture changes do not require a new file handle or cipher. Reuse
	// the current store only when every storage invariant is unchanged; a
	// retention or pressure edit must take effect before the next write.
	g.audit.mu.Lock()
	if g.audit.store != nil && g.audit.unavailable == nil &&
		g.audit.policy.KeyID == p.KeyID && g.audit.policy.Durability == p.Durability &&
		g.audit.policy.RetentionDays == p.RetentionDays && g.audit.policy.MaxBytes == p.MaxBytes &&
		g.audit.policy.MinFreeBytes == p.MinFreeBytes {
		g.audit.policy = p
		g.audit.mu.Unlock()
		g.log.Info("audit policy applied", "results", p.ResultMode, "durability", p.Durability,
			"retention_days", p.RetentionDays, "max_bytes", p.MaxBytes, "key_id", p.KeyID)
		return
	}
	g.audit.mu.Unlock()
	if g.cfg.Secrets == nil {
		g.unrecorded(p, errors.New("secret resolver is unavailable"))
		return
	}
	encoded, ok, err := g.cfg.Secrets(g.lifeCtx, secrets.CallsEncryptionKeyRef(p.KeyID))
	if err == nil && !ok {
		// Compatibility with ledgers enabled before key-specific vault entries
		// existed. The id check below prevents a legacy current key from being
		// mistaken for the configured historical key.
		encoded, ok, err = g.cfg.Secrets(g.lifeCtx, secrets.CallsEncryptionRef())
	}
	if err != nil || !ok {
		if err == nil {
			err = errors.New("audit encryption key is missing")
		}
		g.unrecorded(p, err)
		return
	}
	key, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		if err == nil {
			err = calllog.ErrBadKey
		}
		g.unrecorded(p, err)
		return
	}
	keyID, err := calllog.KeyID(key)
	if err == nil && keyID != p.KeyID {
		err = fmt.Errorf("audit key id %q does not match configured %q", keyID, p.KeyID)
	}
	if err != nil {
		zeroBytes(key)
		g.unrecorded(p, err)
		return
	}
	root, err := calllog.DefaultDir(g.resolver)
	if err != nil {
		zeroBytes(key)
		g.unrecorded(p, err)
		return
	}
	store, err := calllog.Open(calllog.Options{
		Root: root, Key: key, KeyID: keyID, Durability: calllog.Durability(p.Durability),
		RetentionDays: p.RetentionDays, MaxBytes: p.MaxBytes, MinFreeBytes: p.MinFreeBytes,
	})
	zeroBytes(key)
	if err != nil {
		g.unrecorded(p, err)
		return
	}
	g.swapStore(p, store, nil)
	g.log.Info("audit policy applied", "results", p.ResultMode, "durability", p.Durability,
		"retention_days", p.RetentionDays, "max_bytes", p.MaxBytes, "key_id", p.KeyID)
}

// openMetadataOnly opens the keyless store: bounded metadata lines and
// frames, no payloads. A failure here leaves the gateway serving, as a
// failure of the evidence tier now does too — the difference between the two
// is what each RECORDS, never what either one may refuse.
func (g *gateway) openMetadataOnly(p registry.ResolvedCallsPolicy) {
	root, err := calllog.DefaultDir(g.resolver)
	if err == nil {
		var store *calllog.Store
		store, err = calllog.Open(calllog.Options{
			Root: root, Durability: calllog.DurabilityWrite,
			RetentionDays: p.RetentionDays, MaxBytes: p.MaxBytes, MinFreeBytes: p.MinFreeBytes,
		})
		if err == nil {
			g.swapStore(p, store, nil)
			g.log.Info("recording call metadata", "retention_days", p.RetentionDays)
			return
		}
	}
	g.swapStore(p, nil, nil)
	g.log.Warn("call metadata will not be recorded; calls are unaffected", "error", err)
}

// unrecorded takes the evidence tier out of service for one reason: the
// store is dropped carrying that error, and the operator is told the same
// thing. Both halves matter and they are different readers — swapStore's
// error is what `agenthub calls status` reports, the log line is what
// someone tailing the daemon sees — so they must not be able to disagree.
//
// They already had: the policy-validation branch recorded a wrapped
// "invalid audit policy: ..." and logged the bare cause, so the status
// command named the problem and the log did not. Seven copies of a two-line
// pair is how that happens.
func (g *gateway) unrecorded(p registry.ResolvedCallsPolicy, err error) {
	g.swapStore(p, nil, err)
	g.log.Error("ledger unavailable; calls run unrecorded", "error", err)
}

func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func (g *gateway) swapStore(p registry.ResolvedCallsPolicy, store *calllog.Store, unavailable error) {
	// The frame switches follow the store, so a policy change cannot leave a
	// server writing frames into a ledger nobody reads. capture follows the
	// evidence tier: without a key there is nothing to seal a body with.
	//
	// The sink moves BEFORE the old store can close, so the only frames that
	// reach a closed store are the ones already past the switch, and those
	// are dropped and counted rather than written anywhere.
	var sink downstream.FrameSink
	if store != nil {
		sink = store
	}
	g.traces.setSink(sink, store.HasKey() && p.Enabled)
	g.audit.swap(p, store, unavailable)
}

// retireLocked hands a store nothing holds any more to a goroutine that
// closes it. Its error is logged and goes no further: the store was already
// out of service, and the gateway keeps serving whether or not its last fsync
// succeeded. Called with mu held.
//
// After close() has run nothing waits for the goroutine; that can only be a
// swap racing the gateway's own shutdown, and the process exit that follows
// releases the descriptors either way.
func (m *ledgerManager) retireLocked(store *calllog.Store) {
	closeStore, counted := m.closeStore, !m.shut
	if counted {
		m.closing.Add(1)
	}
	go func() {
		if counted {
			defer m.closing.Done()
		}
		if err := closeStore(store); err != nil {
			m.log.Error("retired ledger store did not close cleanly", "error", err)
		}
	}()
}

// swap installs a new current store. The store it replaced is closed in the
// background when nothing holds it; a store a span still holds is retired,
// and the span's release closes it.
func (m *ledgerManager) swap(p registry.ResolvedCallsPolicy, store *calllog.Store, unavailable error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	old := m.store
	m.policy, m.store, m.unavailable = p, store, unavailable
	if old == nil || old == store {
		return
	}
	if m.refs[old] > 0 {
		m.retired[old] = struct{}{}
		return
	}
	m.retireLocked(old)
}

// acquire returns the current policy and store with a reference taken on the
// store. The read and the reference are one critical section, which is what
// makes the store safe to write to after mu is released. A nil store takes no
// reference.
func (m *ledgerManager) acquire() (registry.ResolvedCallsPolicy, *calllog.Store) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.store != nil {
		m.refs[m.store]++
	}
	return m.policy, m.store
}

// release drops one reference. When that was the last reference to a
// retired store, the store is closed in the background.
func (m *ledgerManager) release(store *calllog.Store) {
	if store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	n, ok := m.refs[store]
	if !ok {
		// close() has already taken every store; there is nothing to count.
		return
	}
	if n > 1 {
		m.refs[store] = n - 1
		return
	}
	delete(m.refs, store)
	if _, retired := m.retired[store]; !retired {
		return
	}
	delete(m.retired, store)
	m.retireLocked(store)
}

// releaseStore drops a span's reference; see release.
func (g *gateway) releaseStore(store *calllog.Store) { g.audit.release(store) }

func (m *ledgerManager) close() error {
	m.mu.Lock()
	stores := make([]*calllog.Store, 0, len(m.retired)+1)
	for store := range m.retired {
		stores = append(stores, store)
	}
	if m.store != nil {
		stores = append(stores, m.store)
	}
	m.retired, m.store = map[*calllog.Store]struct{}{}, nil
	// A span still in flight now writes into a closed store and gets
	// ErrClosed, as it did before references existed; its release finds no
	// count and does nothing.
	m.refs = map[*calllog.Store]int{}
	m.shut = true
	m.mu.Unlock()
	var errs []error
	for _, store := range stores {
		if err := store.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	// Then the closes already handed off. Exit waits for them as it waits
	// for the stores above: the failure direction is a late exit on a wedged
	// disk, never a retired store's last records left unsynced. Their errors
	// were logged where they happened.
	m.closing.Wait()
	return errors.Join(errs...)
}

// ledgerBegin opens the span for one upstream request. It records; it does
// NOT decide.
//
// It never refuses a call it cannot record
// (docs/decisions/0011-a-call-that-cannot-be-recorded-still-runs.md): the
// ledger has no permission role, and making a full disk or a missing key stop
// a client's work put an availability failure in the path of every call while
// the thing it protected — knowing what happened — was already lost the
// moment the write failed. What is left is a record that can be incomplete
// and says so, in the log and by the gap itself.
//
// Every failure below therefore costs the timeline a line and nothing else.
func (g *gateway) ledgerBegin(req *mcp.Request) {
	m := g.audit
	if m == nil {
		return
	}
	p, store := m.acquire()
	if store == nil {
		return
	}
	// The reference passes to the span on success; every early return
	// below gives it back.
	registered := false
	defer func() {
		if !registered {
			g.releaseStore(store)
		}
	}()
	callID, err := calllog.NewCallID()
	if err != nil {
		g.ledgerDropped("call id", req.Method, err)
		return
	}
	started := time.Now().UTC()
	var request calllog.PayloadRef
	if store.HasKey() {
		request, err = store.PutPayload(started, callID, calllog.PayloadRequest, req.Params)
		if err != nil {
			// The metadata line still goes in; losing the params costs the
			// reader the body, not the fact.
			g.ledgerDropped("request payload", req.Method, err)
			request = calllog.PayloadRef{}
		}
	}
	common := g.ledgerCommon(callID, req, started)
	received := common
	received.Kind = calllog.EventReceived
	if store.HasKey() && request.Length > 0 {
		received.Request = &request
	}
	if err := store.Append(received); err != nil {
		g.ledgerDropped("received record", req.Method, err)
		return
	}
	span := &ledgerSpan{store: store, policy: p, started: started, common: common}
	m.mu.Lock()
	displaced := m.spans[req.ID.Key()]
	m.spans[req.ID.Key()] = span
	m.mu.Unlock()
	registered = true
	if displaced != nil {
		// A reused request id replaces the span it collides with, which can
		// never finish now; its reference goes with it.
		g.releaseStore(displaced.store)
	}
}

// ledgerDropped reports one record the ledger could not take. It is the whole
// of what a write failure now costs, so it is logged at Error: nothing else
// in the process says the history has a hole in it.
func (g *gateway) ledgerDropped(what, method string, err error) {
	g.log.Error("ledger record dropped; the call is unaffected",
		"record", what, "method", method, "error", err)
}

// ledgerRoute records where a call was sent, with its complete effective
// arguments. Like ledgerBegin it observes provenance and decides nothing, so
// a failure here also costs a line and never the call.
func (g *gateway) ledgerRoute(id mcp.ID, route router.Route, args json.RawMessage, provider string) {
	span := g.ledgerSpan(id)
	if span == nil {
		return
	}
	span.route, span.provider = route, provider
	e := span.common
	e.TS, e.Kind = time.Now().UTC(), calllog.EventRouted
	e.Exposed, e.Server, e.Tool = boundedLedgerText(span.common.Exposed), boundedLedgerText(route.ServerID), boundedLedgerText(route.RawTool)
	e.Provider = provider
	if span.store.HasKey() {
		ref, err := span.store.PutPayload(e.TS, span.common.CallID, calllog.PayloadEffectiveArgs, args)
		if err != nil {
			g.ledgerDropped("effective arguments", mcp.MethodToolsCall, err)
		} else {
			e.EffectiveArgs = &ref
		}
	}
	if err := span.store.Append(e); err != nil {
		g.ledgerDropped("routed record", mcp.MethodToolsCall, err)
	}
}

// ledgerCommon is the identity every record of one upstream request carries:
// who asked, over which face, under which policy generation, and — since
// every method is recorded now, not only tools/call — which method it was.
//
// One function because the two paths that build it were one copy apart, and
// the copy that drifts is the one that leaves a record nobody can join.
func (g *gateway) ledgerCommon(callID string, req *mcp.Request, started time.Time) calllog.Event {
	face := g.cfg.Face
	if face == "" {
		face = "stdio"
	}
	face = boundedLedgerText(face)
	return calllog.Event{
		TS: started, CallID: callID, Client: boundedLedgerText(g.cfg.ClientID),
		Session:   boundedLedgerText(face + ":" + g.cfg.ClientID),
		RequestID: boundedLedgerText(req.ID.String()), Face: face,
		Method:     boundedLedgerText(req.Method),
		Protocol:   boundedLedgerText(g.ledgerRequestProtocol(req.Params)),
		PolicyRev:  g.ledgerPolicyRev(),
		CallerTier: boundedLedgerText(string(g.cfg.CallerTier)),
	}
}

// ledgerCallID returns the ledger id of one in-flight request, or "" when
// nothing is being recorded for it.
func (g *gateway) ledgerCallID(id mcp.ID) string {
	if span := g.ledgerSpan(id); span != nil {
		return span.common.CallID
	}
	return ""
}

func (g *gateway) ledgerSetExposed(id mcp.ID, exposed string) {
	if span := g.ledgerSpan(id); span != nil {
		span.common.Exposed = boundedLedgerText(exposed)
	}
}

// ledgerSetSurface records which of agenthub's own surfaces the name reached.
// It is set after classification and before anything acts on it, so a call
// that fails a gate still says what it was asking for.
func (g *gateway) ledgerSetSurface(id mcp.ID, surface string) {
	if span := g.ledgerSpan(id); span != nil {
		span.common.Surface = boundedLedgerText(surface)
	}
}

func (g *gateway) ledgerMarkFailure(id mcp.ID, err error) {
	span := g.ledgerSpan(id)
	if span == nil {
		return
	}
	var blocked *pipeline.BlockedError
	if errors.As(err, &blocked) {
		span.gate, span.code = blocked.Gate, blocked.Code
	}
}

func (g *gateway) ledgerSpan(id mcp.ID) *ledgerSpan {
	if g.audit == nil {
		return nil
	}
	g.audit.mu.Lock()
	defer g.audit.mu.Unlock()
	return g.audit.spans[id.Key()]
}

func (g *gateway) ledgerFinishResponse(res *mcp.Response) error {
	if g.audit == nil || res == nil {
		return nil
	}
	g.audit.mu.Lock()
	span := g.audit.spans[res.ID.Key()]
	if span != nil {
		delete(g.audit.spans, res.ID.Key())
	}
	g.audit.mu.Unlock()
	if span == nil {
		return nil
	}
	defer g.releaseStore(span.store)
	return span.finishResponse(res)
}

func (g *gateway) ledgerFinishCancelled(id mcp.ID) {
	if g.audit == nil {
		return
	}
	g.audit.mu.Lock()
	span := g.audit.spans[id.Key()]
	if span != nil {
		delete(g.audit.spans, id.Key())
	}
	g.audit.mu.Unlock()
	if span == nil {
		return
	}
	defer g.releaseStore(span.store)
	e := span.finished("cancelled", nil)
	if err := span.store.Append(e); err != nil {
		g.log.Error("audit cancellation record failed", "call_id", span.common.CallID, "error", err)
	}
}

func (s *ledgerSpan) finishResponse(res *mcp.Response) error {
	outcome := "success"
	var payload []byte
	toolError := false
	if res.Error != nil {
		outcome = "protocol_error"
		if s.gate != "" {
			outcome = "denied"
		} else if res.Error.Code == codeRetryBusy {
			outcome = "busy"
		}
		payload, _ = json.Marshal(res.Error)
	} else {
		payload = res.Result
		var result mcp.CallResult
		if json.Unmarshal(res.Result, &result) == nil && result.IsError {
			outcome, toolError = "tool_error", true
		}
	}
	e := s.finished(outcome, res.Error)
	e.ToolError, e.ResultMode, e.ResultBytes = toolError, s.policy.ResultMode, len(payload)

	capture := false
	stored := payload
	switch s.policy.ResultMode {
	case "none":
	case "errors":
		capture = res.Error != nil || toolError
	case "truncated":
		capture = true
		if len(stored) > s.policy.ResultBytes {
			stored = stored[:s.policy.ResultBytes]
			e.ResultCut = true
		}
	case "full":
		capture = true
	default:
		return fmt.Errorf("audit: unknown result mode %q", s.policy.ResultMode)
	}
	if capture && s.store.HasKey() {
		ref, err := s.store.PutPayload(e.TS, s.common.CallID, calllog.PayloadResult, stored)
		if err != nil {
			// Same trade as the request half: the record keeps its line
			// without the body. Dropping the whole line because its payload
			// would not fit loses the outcome too, and the outcome is the
			// part no other stream carries.
			ref = calllog.PayloadRef{}
		}
		if ref.Length > 0 {
			e.Result = &ref
		}
		if e.ResultCut {
			e.ResultCapture = "truncated"
		} else {
			e.ResultCapture = "full"
		}
	} else {
		e.ResultCapture = "none"
	}
	// The error reaches reply(), which logs it and serves the response
	// regardless: by now the call has run.
	return s.store.Append(e)
}

func (s *ledgerSpan) finished(outcome string, rpcErr *mcp.Error) calllog.Event {
	e := s.common
	e.TS, e.Kind, e.Outcome = time.Now().UTC(), calllog.EventFinished, outcome
	e.DurationMs = time.Since(s.started).Milliseconds()
	e.Server, e.Tool, e.Provider = boundedLedgerText(s.route.ServerID), boundedLedgerText(s.route.RawTool), s.provider
	e.Gate, e.Code = s.gate, s.code
	if rpcErr != nil {
		if e.Code == "" {
			e.Code = strconv.Itoa(rpcErr.Code)
		}
		e.Error = boundedLedgerText(rpcErr.Message)
	}
	return e
}

func boundedLedgerText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if len(s) <= ledgerTextBound {
		return s
	}
	return s[:ledgerTextBound]
}

func (g *gateway) ledgerPolicyRev() uint64 {
	if snap := g.snap.Load(); snap != nil {
		return snap.Generation
	}
	return 0
}

func (g *gateway) ledgerProtocol() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.protocol != "" {
		return g.protocol
	}
	if g.stateless {
		return mcp.Version2026
	}
	return "stateful"
}

func (g *gateway) ledgerRequestProtocol(params json.RawMessage) string {
	var probe struct {
		Meta *mcp.RequestMeta `json:"_meta"`
	}
	if json.Unmarshal(params, &probe) == nil && probe.Meta != nil && probe.Meta.ProtocolVersion != "" {
		return probe.Meta.ProtocolVersion
	}
	return g.ledgerProtocol()
}
