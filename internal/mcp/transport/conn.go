package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// conn implements Transport over a raw byte stream (child stdin/stdout for
// stdio; in-memory pipes in tests). It owns the single read loop that
// dispatches responses, answers peer requests inline, and fires
// list_changed callbacks.
//
// Failure model: any read-side error (EOF, malformed frame, oversized
// frame) or write-side I/O error moves the conn into a terminal failed
// state — failErr is set once and never cleared, every pending call is
// released with it, and later Call/Notify return it immediately. The only
// non-terminal error is an oversized *outgoing* frame, which is rejected
// before any byte hits the wire.
type conn struct {
	fw  *mcp.FrameWriter
	fr  *mcp.FrameReader
	wc  io.Closer // write side (child stdin); closed on Close
	log *slog.Logger

	// ctx is the connection lifetime context handed to peer handlers;
	// cancelled when the conn fails or closes.
	ctx    context.Context
	cancel context.CancelFunc

	nextID atomic.Int64

	mu       sync.Mutex
	pending  map[string]chan *mcp.Response
	peer     PeerHandler
	onChange func(ChangeMask)
	failErr  *Error // terminal state; set once under mu
	// reqMeta, when non-nil, switches the conn into 2026-07-28 stateless
	// mode: every outgoing request and notification carries it as _meta.
	// Set once by Handshake (via setNegotiated), before concurrent calls.
	reqMeta *mcp.RequestMeta
	// The stdio subscription shares the read loop with ordinary requests.
	// Only acknowledged events with this request ID reach the callback.
	listenStarted bool
	listenID      mcp.ID
	listenAck     bool
	listenTools   bool
	listenRefresh bool // on re-subscription, re-list to cover the delivery gap

	readDone  chan struct{}
	closeOnce sync.Once

	// stderrFn / shutdown are optional hooks installed by the stdio
	// transport before start(): stderr tail snapshot and process reaping.
	stderrFn func() string
	shutdown func()
}

// newConn builds a conn over w/r with the given frame size bound. The
// caller must invoke start() exactly once after installing optional hooks.
func newConn(w io.WriteCloser, r io.Reader, maxFrame int) *conn {
	ctx, cancel := context.WithCancel(context.Background())
	return &conn{
		fw:       mcp.NewFrameWriter(w),
		fr:       mcp.NewFrameReaderSize(r, maxFrame),
		wc:       w,
		log:      slog.New(slog.DiscardHandler),
		ctx:      ctx,
		cancel:   cancel,
		pending:  make(map[string]chan *mcp.Response),
		readDone: make(chan struct{}),
	}
}

func (c *conn) start() { go c.readLoop() }

// fail moves the conn into the terminal failed state (first caller wins)
// and releases every pending call by closing its channel; Call translates
// a closed channel into the stored failErr.
func (c *conn) fail(err *Error) {
	c.mu.Lock()
	if c.failErr == nil {
		c.failErr = err
	}
	for key, ch := range c.pending {
		delete(c.pending, key)
		close(ch)
	}
	c.mu.Unlock()
	c.cancel()
}

func (c *conn) failedErr() *Error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failErr
}

func (c *conn) readLoop() {
	defer close(c.readDone)
	for {
		line, err := c.fr.Next()
		if err != nil {
			// EOF, read error, or oversized frame: the stream is dead or
			// undefined mid-frame. All pending calls end ClassUnavailable
			// (process exit / stdout close contract).
			c.fail(&Error{Class: ClassUnavailable, Err: fmt.Errorf("downstream read: %w", err)})
			return
		}
		msg, perr := mcp.ParseMessage(line)
		if perr != nil {
			// Malformed frame: typed protocol error. We choose to close
			// the connection — a peer that emits garbage cannot be trusted
			// to keep framing intact — but the process never crashes.
			c.fail(&Error{Class: ClassUnavailable, Err: perr})
			return
		}
		switch m := msg.(type) {
		case *mcp.Response:
			c.deliver(m)
		case *mcp.Request:
			c.handlePeer(m)
		case *mcp.Notification:
			c.handleNotification(m)
		}
	}
}

func (c *conn) deliver(resp *mcp.Response) {
	c.mu.Lock()
	if c.listenID.IsSet() && c.listenID.Key() == resp.ID.Key() {
		c.listenID = mcp.ID{} // retain the acknowledged filter for the listener
	}
	ch, ok := c.pending[resp.ID.Key()]
	if ok {
		delete(c.pending, resp.ID.Key())
	}
	c.mu.Unlock()
	if ok {
		ch <- resp // buffered(1); never blocks the read loop
	}
	// Unmatched responses (cancelled calls racing a late reply) are dropped.
}

// handlePeer answers a server-initiated reverse RPC inline on the read loop.
//
// The reply is invokePeer's — the same normalisation both HTTP transports
// use, and the one whose own comment says it mirrors the stdio contract while
// this function held the stdio copy of that contract. Three call sites and
// two implementations is how a reverse-RPC answer comes to differ by
// transport for no reason anybody chose. What stays here is the half that
// genuinely is stdio's: writing the frame, and what an oversized one costs.
func (c *conn) handlePeer(req *mcp.Request) {
	c.mu.Lock()
	h := c.peer
	c.mu.Unlock()

	resp := invokePeer(c.ctx, h, req)
	if err := c.fw.WriteFrame(resp); err != nil {
		if errors.Is(err, mcp.ErrFrameTooLarge) {
			// Replace the oversized reply with an in-band error; the
			// stream itself is still intact.
			_ = c.fw.WriteFrame(mcp.NewErrorResponse(req.ID, &mcp.Error{
				Code:    mcp.CodeInternalError,
				Message: "peer response exceeds frame size limit",
			}))
			return
		}
		c.fail(&Error{Class: ClassUnavailable, Err: fmt.Errorf("write peer response: %w", err)})
	}
}

func (c *conn) handleNotification(n *mcp.Notification) {
	mask, changed := changeMaskFor(n.Method)
	ack := n.Method == mcp.NotificationSubscriptionsAcknowledged
	if !changed && !ack {
		return
	}
	c.mu.Lock()
	fn := c.onChange
	if c.reqMeta != nil {
		var params mcp.SubscriptionsAcknowledgedParams
		switch {
		case !c.listenID.IsSet() || json.Unmarshal(n.Params, &params) != nil ||
			params.Meta == nil || params.Meta.SubscriptionID.Key() != c.listenID.Key():
			fn = nil
		case ack && !c.listenAck:
			c.listenAck = true
			c.listenTools = params.Notifications.ToolsListChanged
			changed = c.listenTools && c.listenRefresh
			mask = ChangeTools
		case ack || !c.listenTools || mask != ChangeTools:
			fn = nil
		}
	}
	c.mu.Unlock()
	if changed && fn != nil {
		fn(mask)
	}
}

// setNegotiated implements negotiatedSetter: Handshake records the outcome
// here. The version itself is not needed — a non-nil meta is the 2026 gate.
func (c *conn) setNegotiated(_ string, meta *mcp.RequestMeta) {
	c.mu.Lock()
	c.reqMeta = meta
	c.mu.Unlock()
}

func (c *conn) currentMeta() *mcp.RequestMeta {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reqMeta
}

// Call implements Transport.
func (c *conn) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	raw, err := marshalRequestParams(params, c.currentMeta())
	if err != nil {
		return nil, err
	}
	return callWithVersionRetry(ctx, method, raw, func(params json.RawMessage) (json.RawMessage, error) {
		return c.callWire(ctx, method, params)
	})
}

func (c *conn) callWire(ctx context.Context, method string, params json.RawMessage) (json.RawMessage, error) {
	id, ch, err := c.sendWireRequest(method, params)
	if err != nil {
		return nil, err
	}

	select {
	case <-ctx.Done():
		c.removePending(id)
		// Discovery can precede a legacy handshake. Do not send a
		// cancellation notification to a peer waiting for initialize.
		if method != mcp.MethodDiscover {
			c.sendCancelled(id, ctx)
		}
		return nil, ctx.Err()
	case resp := <-ch:
		return c.callResult(resp)
	}
}

// sendRequest registers a response slot before writing the request. Handshake
// can keep two outstanding request IDs without introducing another read loop.
func (c *conn) sendRequest(method string, params any) (mcp.ID, <-chan *mcp.Response, error) {
	raw, err := marshalRequestParams(params, c.currentMeta())
	if err != nil {
		return mcp.ID{}, nil, err
	}
	return c.sendWireRequest(method, raw)
}

func (c *conn) sendWireRequest(method string, raw json.RawMessage) (mcp.ID, <-chan *mcp.Response, error) {
	id := mcp.NewIntID(c.nextID.Add(1))
	ch := make(chan *mcp.Response, 1)

	c.mu.Lock()
	if c.failErr != nil {
		fe := c.failErr
		c.mu.Unlock()
		return mcp.ID{}, nil, fe
	}
	c.pending[id.Key()] = ch
	if method == mcp.MethodSubscriptionsListen {
		c.listenID = id
		c.listenAck = false
		c.listenTools = false
	}
	c.mu.Unlock()

	if err := c.fw.WriteFrame(mcp.NewRequest(id, method, raw)); err != nil {
		c.removePending(id)
		if errors.Is(err, mcp.ErrFrameTooLarge) {
			// Nothing was written; the connection is still healthy, and
			// retrying the same oversized payload can never succeed.
			return mcp.ID{}, nil, &Error{Class: ClassFatal, Err: err}
		}
		fe := &Error{Class: ClassUnavailable, Err: err}
		c.fail(fe)
		return mcp.ID{}, nil, fe
	}

	return id, ch, nil
}

// callResult handles both an RPC response and a slot closed by fail.
func (c *conn) callResult(resp *mcp.Response) (json.RawMessage, error) {
	if resp == nil {
		fe := c.failedErr()
		if fe == nil { // cannot happen: channels close only after failErr is set
			fe = &Error{Class: ClassUnavailable, Err: ErrClosed}
		}
		return nil, fe
	}
	if resp.Error != nil {
		return nil, &Error{Class: ClassFatal, Err: resp.Error}
	}
	return resp.Result, nil
}

// Notify implements Transport.
func (c *conn) Notify(_ context.Context, method string, params any) error {
	raw, err := marshalParams(params)
	if err != nil {
		return &Error{Class: ClassFatal, Err: err}
	}
	if raw, err = injectMeta(raw, c.currentMeta()); err != nil {
		return &Error{Class: ClassFatal, Err: err}
	}
	if fe := c.failedErr(); fe != nil {
		return fe
	}
	if err := c.fw.WriteFrame(mcp.NewNotification(method, raw)); err != nil {
		if errors.Is(err, mcp.ErrFrameTooLarge) {
			return &Error{Class: ClassFatal, Err: err}
		}
		fe := &Error{Class: ClassUnavailable, Err: err}
		c.fail(fe)
		return fe
	}
	return nil
}

// sendCancelled forwards notifications/cancelled for an abandoned call.
// Best-effort by contract: write errors are ignored (a dead pipe is about
// to be reported by the read loop anyway).
func (c *conn) sendCancelled(id mcp.ID, ctx context.Context) {
	if c.failedErr() != nil {
		return
	}
	reason := ""
	if err := ctx.Err(); err != nil {
		reason = err.Error()
	}
	raw, err := json.Marshal(mcp.CancelledParams{RequestID: id, Reason: reason})
	if err != nil {
		return
	}
	if raw, err = injectMeta(raw, c.currentMeta()); err != nil {
		return
	}
	_ = c.fw.WriteFrame(mcp.NewNotification(mcp.NotificationCancelled, raw))
}

func (c *conn) removePending(id mcp.ID) {
	c.mu.Lock()
	delete(c.pending, id.Key())
	c.mu.Unlock()
}

// OnPeerRequest implements Transport.
func (c *conn) OnPeerRequest(h PeerHandler) {
	c.mu.Lock()
	c.peer = h
	c.mu.Unlock()
}

// OnListChanged implements Transport.
func (c *conn) OnListChanged(fn func(mask ChangeMask)) {
	c.mu.Lock()
	c.onChange = fn
	start := fn != nil && c.reqMeta != nil && !c.listenStarted
	if start {
		c.listenStarted = true
	}
	c.mu.Unlock()
	if start {
		// The listen request stays active independently of ordinary calls.
		// Call also handles an explicit version rejection before a stream opens.
		go c.listenForToolChanges()
	}
}

func (c *conn) listenForToolChanges() {
	params := mcp.SubscriptionsListenParams{
		Notifications: mcp.SubscriptionFilter{ToolsListChanged: true},
	}
	for c.ctx.Err() == nil {
		_, err := c.Call(c.ctx, mcp.MethodSubscriptionsListen, params)
		if c.ctx.Err() != nil {
			return
		}
		c.mu.Lock()
		accepted := c.listenTools
		c.listenRefresh = accepted
		c.mu.Unlock()
		if err != nil || !accepted {
			c.log.Warn("stdio tool catalog subscription stopped",
				"accepted", accepted, "error", err)
			return
		}

		// A completed subscription leaves the pipe open. Pace the next
		// listen even if the server immediately completes every request.
		timer := time.NewTimer(defaultRetryBase)
		select {
		case <-c.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// Stderr implements Transport.
func (c *conn) Stderr() string {
	if c.stderrFn == nil {
		return ""
	}
	return c.stderrFn()
}

// Close implements Transport. It fails pending calls, closes the write
// side (EOF for a well-behaved child), then runs the shutdown hook (which
// for stdio waits for the process with a kill escalation).
func (c *conn) Close() error {
	c.closeOnce.Do(func() {
		c.fail(&Error{Class: ClassUnavailable, Err: ErrClosed})
		_ = c.wc.Close()
		if c.shutdown != nil {
			c.shutdown()
		}
	})
	return nil
}

// marshalParams turns Call/Notify params into raw JSON. nil stays nil
// (params member omitted); json.RawMessage passes through verbatim.
func marshalParams(params any) (json.RawMessage, error) {
	switch p := params.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		return p, nil
	default:
		raw, err := json.Marshal(params)
		if err != nil {
			return nil, fmt.Errorf("encode params: %w", err)
		}
		return raw, nil
	}
}
