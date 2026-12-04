package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/dinstein/agent-hub/internal/mcp"
)

func TestInitializeNegotiation(t *testing.T) {
	tests := []struct {
		name          string
		serverVersion string
		wantVersion   string
		wantErr       bool
	}{
		{name: "exact 2025-11-25", serverVersion: "2025-11-25", wantVersion: "2025-11-25"},
		{name: "downgrade 2025-06-18", serverVersion: "2025-06-18", wantVersion: "2025-06-18"},
		{name: "downgrade 2025-03-26", serverVersion: "2025-03-26", wantVersion: "2025-03-26"},
		{name: "unsupported old", serverVersion: "2024-11-05", wantErr: true},
		{name: "unsupported garbage", serverVersion: "v99", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, p := newPipeConn(t, mcp.MaxFrameSize)
			serverSaw := make(chan mcp.InitializeParams, 1)
			gotInitialized := make(chan bool, 1)
			go func() {
				req := p.nextRequest()
				if req.Method != mcp.MethodInitialize {
					p.t.Errorf("first request %q, want initialize", req.Method)
				}
				var ip mcp.InitializeParams
				if err := json.Unmarshal(req.Params, &ip); err != nil {
					p.t.Errorf("decode initialize params: %v", err)
				}
				serverSaw <- ip
				result, _ := json.Marshal(mcp.InitializeResult{
					ProtocolVersion: tt.serverVersion,
					Capabilities:    json.RawMessage(`{"tools":{"listChanged":true}}`),
					ServerInfo:      mcp.Implementation{Name: "fake", Version: "0"},
				})
				p.writeFrame(mcp.NewResponse(req.ID, result))
				if tt.wantErr {
					return // client fails before sending initialized
				}
				n, ok := p.next().(*mcp.Notification)
				gotInitialized <- ok && n.Method == mcp.NotificationInitialized
			}()

			res, err := initializeLegacy(testCtx(t), c, mcp.Implementation{Name: "agenthub", Version: "test"}, mcp.ProtocolVersion)

			ip := <-serverSaw
			if ip.ProtocolVersion != mcp.ProtocolVersion {
				t.Fatalf("client declared %q, want %q", ip.ProtocolVersion, mcp.ProtocolVersion)
			}
			if ip.ClientInfo.Name != "agenthub" {
				t.Fatalf("clientInfo %+v", ip.ClientInfo)
			}

			if tt.wantErr {
				if !errors.Is(err, mcp.ErrUnsupportedVersion) {
					t.Fatalf("err = %v, want ErrUnsupportedVersion", err)
				}
				var te *Error
				if !errors.As(err, &te) || te.Class != ClassFatal {
					t.Fatalf("err = %v, want ClassFatal (handshake failure must not trip the breaker)", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if res.ProtocolVersion != tt.wantVersion {
				t.Fatalf("negotiated %q, want %q", res.ProtocolVersion, tt.wantVersion)
			}
			if res.ServerInfo.Name != "fake" {
				t.Fatalf("serverInfo %+v", res.ServerInfo)
			}
			if !<-gotInitialized {
				t.Fatal("server never received notifications/initialized")
			}
		})
	}
}

func TestHandshakeDiscover2026(t *testing.T) {
	c, p := newPipeConn(t, mcp.MaxFrameSize)
	paramsSeen := make(chan mcp.DiscoverParams, 1)
	after := make(chan *mcp.Request, 1)
	go func() {
		req := p.nextRequest()
		if req.Method != mcp.MethodDiscover {
			p.t.Errorf("first request %q, want server/discover", req.Method)
		}
		var dp mcp.DiscoverParams
		if err := json.Unmarshal(req.Params, &dp); err != nil {
			p.t.Errorf("decode discover params: %v", err)
		}
		paramsSeen <- dp
		result, _ := json.Marshal(mcp.DiscoverResult{
			ResultType:        mcp.ResultTypeComplete,
			SupportedVersions: []string{"2026-07-28", "2025-11-25"},
			Capabilities:      json.RawMessage(`{"tools":{"listChanged":true}}`),
			Instructions:      "the stub speaks 2026",
			Meta:              &mcp.ResultMeta{ServerInfo: &mcp.Implementation{Name: "stub2026", Version: "1"}},
		})
		p.writeFrame(mcp.NewResponse(req.ID, result))
		// The stateless path must not send notifications/initialized: the
		// next frame after the handshake has to be the follow-up request.
		next := p.nextRequest()
		after <- next
		p.writeFrame(mcp.NewResponse(next.ID, json.RawMessage(`{"tools":[]}`)))
	}()

	res, err := Handshake(testCtx(t), c, mcp.Implementation{Name: "agenthub", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	dp := <-paramsSeen
	if dp.Meta == nil {
		t.Fatal("discover request carried no _meta")
	}
	if dp.Meta.ProtocolVersion != mcp.Version2026 {
		t.Fatalf("_meta protocolVersion %q, want %q", dp.Meta.ProtocolVersion, mcp.Version2026)
	}
	if dp.Meta.ClientInfo == nil || dp.Meta.ClientInfo.Name != "agenthub" {
		t.Fatalf("_meta clientInfo %+v", dp.Meta.ClientInfo)
	}
	if res.Version != mcp.Version2026 {
		t.Fatalf("negotiated %q, want %q", res.Version, mcp.Version2026)
	}
	if res.ServerInfo.Name != "stub2026" {
		t.Fatalf("serverInfo %+v", res.ServerInfo)
	}
	if _, err := c.Call(testCtx(t), mcp.MethodToolsList, nil); err != nil {
		t.Fatal(err)
	}
	next := <-after
	if next.Method != mcp.MethodToolsList {
		t.Fatalf("frame after handshake was %q, want %q (stateless path must not send notifications/initialized)", next.Method, mcp.MethodToolsList)
	}
	// Post-handshake requests carry the negotiated _meta, even with nil
	// caller params.
	var lp struct {
		Meta *mcp.RequestMeta `json:"_meta"`
	}
	if err := json.Unmarshal(next.Params, &lp); err != nil {
		t.Fatalf("decode tools/list params %s: %v", next.Params, err)
	}
	if lp.Meta == nil || lp.Meta.ProtocolVersion != mcp.Version2026 {
		t.Fatalf("tools/list _meta = %+v, want protocolVersion %q", lp.Meta, mcp.Version2026)
	}
}

func TestHandshakeFallbackToInitialize(t *testing.T) {
	tests := []struct {
		name  string
		reply func(p *fakePeer, req *mcp.Request)
	}{
		{name: "method not found", reply: func(p *fakePeer, req *mcp.Request) {
			p.writeFrame(mcp.NewErrorResponse(req.ID, &mcp.Error{
				Code: mcp.CodeMethodNotFound, Message: "method not found",
			}))
		}},
		// Some pre-2026 servers reject any request before initialize with a
		// generic error instead of method-not-found; a JSON-RPC error reply
		// outside the specification's own range proves the server is alive
		// and old.
		{name: "pre-initialize rejection", reply: func(p *fakePeer, req *mcp.Request) {
			p.writeFrame(mcp.NewErrorResponse(req.ID, &mcp.Error{
				Code: mcp.CodeInvalidRequest, Message: "received request before initialization was complete",
			}))
		}},
		// An SDK's own code in the grandfathered -32000..-32019 band says
		// nothing about the protocol generation, so it still falls back.
		{name: "legacy sdk allocation", reply: func(p *fakePeer, req *mcp.Request) {
			p.writeFrame(mcp.NewErrorResponse(req.ID, &mcp.Error{
				Code: -32001, Message: "sdk-specific failure",
			}))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, p := newPipeConn(t, mcp.MaxFrameSize)
			gotInitialized := make(chan bool, 1)
			go func() {
				tt.reply(p, p.nextRequest())
				req := p.nextRequest()
				if req.Method != mcp.MethodInitialize {
					p.t.Errorf("fallback request %q, want initialize", req.Method)
				}
				result, _ := json.Marshal(mcp.InitializeResult{
					ProtocolVersion: mcp.Version2025,
					Capabilities:    json.RawMessage(`{}`),
					ServerInfo:      mcp.Implementation{Name: "legacy", Version: "0"},
					Instructions:    "be nice",
				})
				p.writeFrame(mcp.NewResponse(req.ID, result))
				n, ok := p.next().(*mcp.Notification)
				gotInitialized <- ok && n.Method == mcp.NotificationInitialized
			}()

			res, err := Handshake(testCtx(t), c, mcp.Implementation{Name: "agenthub", Version: "test"})
			if err != nil {
				t.Fatal(err)
			}
			if res.Version != mcp.Version2025 {
				t.Fatalf("negotiated %q, want %q", res.Version, mcp.Version2025)
			}
			if res.ServerInfo.Name != "legacy" || res.Instructions != "be nice" {
				t.Fatalf("result %+v", res)
			}
			if !<-gotInitialized {
				t.Fatal("server never received notifications/initialized")
			}
		})
	}
}

func TestHandshakeDiscoverNegotiatesLegacy(t *testing.T) {
	// A server may implement server/discover yet only offer pre-2026
	// versions; those still require the stateful initialize handshake.
	c, p := newPipeConn(t, mcp.MaxFrameSize)
	gotInitialized := make(chan bool, 1)
	go func() {
		req := p.nextRequest()
		result, _ := json.Marshal(mcp.DiscoverResult{
			SupportedVersions: []string{"2025-11-25", "2025-06-18"},
			Meta:              &mcp.ResultMeta{ServerInfo: &mcp.Implementation{Name: "mixed", Version: "1"}},
		})
		p.writeFrame(mcp.NewResponse(req.ID, result))
		req = p.nextRequest()
		if req.Method != mcp.MethodInitialize {
			p.t.Errorf("second request %q, want initialize", req.Method)
		}
		initResult, _ := json.Marshal(mcp.InitializeResult{
			ProtocolVersion: mcp.Version2025,
			Capabilities:    json.RawMessage(`{}`),
			ServerInfo:      mcp.Implementation{Name: "mixed", Version: "1"},
		})
		p.writeFrame(mcp.NewResponse(req.ID, initResult))
		n, ok := p.next().(*mcp.Notification)
		gotInitialized <- ok && n.Method == mcp.NotificationInitialized
	}()

	res, err := Handshake(testCtx(t), c, mcp.Implementation{Name: "agenthub", Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Version != mcp.Version2025 {
		t.Fatalf("negotiated %q, want %q", res.Version, mcp.Version2025)
	}
	if !<-gotInitialized {
		t.Fatal("server never received notifications/initialized")
	}
}

func TestHandshakeDiscoverNoMutualVersion(t *testing.T) {
	c, p := newPipeConn(t, mcp.MaxFrameSize)
	go func() {
		req := p.nextRequest()
		result, _ := json.Marshal(mcp.DiscoverResult{
			SupportedVersions: []string{"2099-01-01"},
			Meta:              &mcp.ResultMeta{ServerInfo: &mcp.Implementation{Name: "future", Version: "9"}},
		})
		p.writeFrame(mcp.NewResponse(req.ID, result))
	}()
	_, err := Handshake(testCtx(t), c, mcp.Implementation{Name: "agenthub", Version: "test"})
	if !errors.Is(err, mcp.ErrUnsupportedVersion) {
		t.Fatalf("err = %v, want ErrUnsupportedVersion", err)
	}
	var te *Error
	if !errors.As(err, &te) || te.Class != ClassFatal {
		t.Fatalf("err = %v, want ClassFatal (handshake failure must not trip the breaker)", err)
	}
}

func TestHandshakeConnectionFailurePropagates(t *testing.T) {
	// A dead connection is not an old server: no initialize fallback, the
	// error must reach the circuit breaker unchanged.
	c, p := newPipeConn(t, mcp.MaxFrameSize)
	go func() {
		p.nextRequest()
		_ = p.w.Close() // connection drops before any reply
	}()
	_, err := Handshake(testCtx(t), c, mcp.Implementation{Name: "agenthub", Version: "test"})
	var te *Error
	if !errors.As(err, &te) || te.Class != ClassUnavailable {
		t.Fatalf("err = %v, want ClassUnavailable", err)
	}
}

func TestInitializeMalformedResult(t *testing.T) {
	c, p := newPipeConn(t, mcp.MaxFrameSize)
	go func() {
		req := p.nextRequest()
		p.writeFrame(mcp.NewResponse(req.ID, json.RawMessage(`"not an object"`)))
	}()
	_, err := initializeLegacy(testCtx(t), c, mcp.Implementation{Name: "x", Version: "1"}, mcp.ProtocolVersion)
	var te *Error
	if !errors.As(err, &te) || te.Class != ClassFatal {
		t.Fatalf("err = %v, want ClassFatal decode failure", err)
	}
}

// TestHandshakeKeepsModernServerOnSpecError pins the other direction of the
// same rule: an error code the 2026-07-28 specification allocates for itself
// is an answer only a modern server knows how to give, so the probe must
// surface it rather than retry with the one method such a server does not
// implement. Falling back here is how a reachable server becomes an
// unreachable one.
func TestHandshakeKeepsModernServerOnSpecError(t *testing.T) {
	for _, code := range []int{
		mcp.CodeHeaderMismatch,
		mcp.CodeMissingRequiredClientCapability,
		mcp.CodeUnsupportedProtocolVersion,
	} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			c, p := newPipeConn(t, mcp.MaxFrameSize)
			methods := make(chan string, 4)
			go func() {
				defer close(methods)
				for {
					line, err := p.fr.Next()
					if err != nil {
						return // the client closed: nothing more was sent
					}
					msg, perr := mcp.ParseMessage(line)
					if perr != nil {
						return
					}
					req, ok := msg.(*mcp.Request)
					if !ok {
						continue
					}
					methods <- req.Method
					p.writeFrame(mcp.NewErrorResponse(req.ID, &mcp.Error{
						Code: code, Message: "modern server rejects the probe",
					}))
				}
			}()

			_, err := Handshake(testCtx(t), c, mcp.Implementation{Name: "agenthub", Version: "test"})
			if err == nil {
				t.Fatal("handshake succeeded against a server that rejected the probe")
			}
			var me *mcp.Error
			if !errors.As(err, &me) || me.Code != code {
				t.Fatalf("error %v, want the server's own %d", err, code)
			}
			_ = c.Close()
			var sent []string
			for m := range methods {
				sent = append(sent, m)
			}
			if len(sent) != 1 || sent[0] != mcp.MethodDiscover {
				t.Fatalf("sent %v, want server/discover alone — a spec error must not trigger the initialize fallback", sent)
			}
		})
	}
}

func TestStdioHandshakeWaitsForDiscoveryAfterInitializeError(t *testing.T) {
	c, peer := newPipeConn(t, mcp.MaxFrameSize)
	done := make(chan struct{})
	go func() {
		defer close(done)
		discover := peer.nextRequest()
		initialize := peer.nextRequest()
		if discover.Method != mcp.MethodDiscover || initialize.Method != mcp.MethodInitialize ||
			discover.ID.Key() == initialize.ID.Key() {
			t.Errorf("handshake requests: discover=%+v initialize=%+v", discover, initialize)
		}
		peer.writeFrame(mcp.NewErrorResponse(initialize.ID, &mcp.Error{Code: mcp.CodeMethodNotFound}))
		peer.writeFrame(mcp.NewResponse(discover.ID, json.RawMessage(`{"supportedVersions":["2026-07-28"]}`)))

		// The first frame after negotiating modern must be a tools request,
		// with the negotiated metadata and no legacy completion notification.
		req := peer.nextRequest()
		if req.Method != mcp.MethodToolsList {
			t.Errorf("first request after discovery = %s", req.Method)
		}
		var params struct {
			Meta mcp.RequestMeta `json:"_meta"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Meta.ProtocolVersion != mcp.Version2026 {
			t.Errorf("tools/list params = %s, decode error = %v", req.Params, err)
		}
		peer.writeFrame(mcp.NewResponse(req.ID, json.RawMessage(`{"tools":[]}`)))
	}()

	ctx := testCtx(t)
	result, err := c.handshakeStdio(ctx, mcp.Implementation{Name: "test"}, time.Millisecond)
	if err != nil || result.Version != mcp.Version2026 {
		t.Fatalf("handshake after initialize rejection = %+v, %v", result, err)
	}
	if _, err := c.Call(ctx, mcp.MethodToolsList, nil); err != nil {
		t.Fatal(err)
	}
	<-done
}

func TestStdioHandshakeCancellationClearsBothRequests(t *testing.T) {
	c, peer := newPipeConn(t, mcp.MaxFrameSize)
	ctx, cancel := context.WithCancel(testCtx(t))
	defer cancel()
	go func() {
		peer.nextRequest()
		peer.nextRequest()
		cancel()
	}()
	if _, err := c.handshakeStdio(ctx, mcp.Implementation{Name: "test"}, time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatalf("handshake error = %v, want context cancellation", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) != 0 || c.reqMeta != nil {
		t.Fatalf("abandoned handshake left %d pending requests and metadata %+v", len(c.pending), c.reqMeta)
	}
}
