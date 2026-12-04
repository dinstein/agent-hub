package gateway

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// replyRecorder is a gateway whose upstream writes land in a buffer. It goes
// through the REAL FrameWriter and the real g.reply, so what a test reads
// back is what a client would have received, parsed by the same decoder.
type replyRecorder struct {
	*gateway
	buf *bytes.Buffer
}

func newReplyRecorder(t *testing.T) *replyRecorder {
	t.Helper()
	buf := &bytes.Buffer{}
	return &replyRecorder{
		gateway: &gateway{
			stateless: true,
			fw:        mcp.NewFrameWriter(buf),
			log:       slog.New(slog.DiscardHandler),
		},
		buf: buf,
	}
}

// written parses everything the gateway wrote upstream, in order.
func (r *replyRecorder) written(t *testing.T) []any {
	t.Helper()
	var out []any
	fr := mcp.NewFrameReader(bytes.NewReader(r.buf.Bytes()))
	for {
		line, err := fr.Next()
		if err != nil {
			return out
		}
		msg, perr := mcp.ParseMessage(line)
		if perr != nil {
			t.Fatalf("the gateway wrote a frame that does not parse: %v (%s)", perr, line)
		}
		out = append(out, msg)
	}
}

func TestUnsubscribedStdioNotificationsFollowTheProtocolEra(t *testing.T) {
	t.Parallel()
	g := newReplyRecorder(t)
	g.notifyToolsChanged()
	if out := g.written(t); len(out) != 0 {
		t.Fatalf("modern stdio without a subscription received %v", out)
	}
	g.stateless = false
	g.notifyToolsChanged()
	if out := g.written(t); len(out) != 1 {
		t.Fatalf("legacy stdio received %d notifications, want one", len(out))
	}
}

// TestHonouredFilterDropsWhatNothingProduces: the acknowledgement is the only
// place a client learns a type will never arrive, so the filter it echoes
// must be intersected with reality rather than with the protocol's full
// vocabulary.
func TestHonouredFilterDropsWhatNothingProduces(t *testing.T) {
	t.Parallel()
	got := honouredFilter(mcp.SubscriptionFilter{
		ToolsListChanged:      true,
		PromptsListChanged:    true,
		ResourcesListChanged:  true,
		ResourceSubscriptions: []string{"file:///x"},
	})
	if !got.ToolsListChanged {
		t.Error("tools/list_changed was dropped, and it is the one type this gateway produces")
	}
	if got.PromptsListChanged || got.ResourcesListChanged {
		t.Errorf("honoured a type nothing produces: %+v", got)
	}
	if got.ResourceSubscriptions != nil {
		t.Errorf("ResourceSubscriptions = %v, want nil — this hub subscribes to no individual resource, "+
			"and nil is 'none' where [] would be 'an empty set of them'", got.ResourceSubscriptions)
	}
}

func TestListenAcknowledgesBeforeDeliveryAndCompletesOnShutdown(t *testing.T) {
	t.Parallel()
	g := newReplyRecorder(t)
	params, err := json.Marshal(mcp.SubscriptionsListenParams{
		Notifications: mcp.SubscriptionFilter{ToolsListChanged: true, PromptsListChanged: true},
		Meta:          &mcp.RequestMeta{ProtocolVersion: mcp.Version2026},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := mcp.NewIntID(4)
	g.handleSubscriptionsListen(mcp.NewRequest(id, mcp.MethodSubscriptionsListen, params))
	g.notifyToolsChanged()
	g.closeSubscriptions()
	g.notifyToolsChanged()

	out := g.written(t)
	if len(out) != 3 {
		t.Fatalf("wrote %d messages, want acknowledge, event and completion", len(out))
	}
	for i, method := range []string{mcp.NotificationSubscriptionsAcknowledged, mcp.NotificationToolsListChanged} {
		n, ok := out[i].(*mcp.Notification)
		if !ok || n.Method != method {
			t.Fatalf("frame %d = %#v, want %s", i, out[i], method)
		}
		var params mcp.SubscriptionsAcknowledgedParams
		if err := json.Unmarshal(n.Params, &params); err != nil || params.Meta == nil ||
			params.Meta.SubscriptionID.Key() != id.Key() {
			t.Fatalf("notification %s has invalid correlation: %s", method, n.Params)
		}
		if i == 0 && (!params.Notifications.ToolsListChanged || params.Notifications.PromptsListChanged) {
			t.Fatalf("acknowledged %+v, want tools only", params.Notifications)
		}
	}
	res, ok := out[2].(*mcp.Response)
	if !ok || res.Error != nil || res.ID.Key() != id.Key() {
		t.Fatalf("graceful close frame: %#v", out[2])
	}
}

// TestListenRejectsUnreadableParams: fail-closed on a malformed filter rather
// than defaulting to one, since either default would be a guess about what
// the client may see.
func TestListenRejectsUnreadableParams(t *testing.T) {
	t.Parallel()
	g := newReplyRecorder(t)

	g.handleSubscriptionsListen(&mcp.Request{
		ID: mcp.NewIntID(5), Method: mcp.MethodSubscriptionsListen,
		Params: json.RawMessage(`{"notifications":"not an object"}`),
	})

	out := g.written(t)
	if len(out) != 1 {
		t.Fatalf("wrote %d messages, want one error response", len(out))
	}
	res, ok := out[0].(*mcp.Response)
	if !ok || res.Error == nil {
		t.Fatalf("got %#v, want a JSON-RPC error response", out[0])
	}
	if res.Error.Code != mcp.CodeInvalidParams {
		t.Errorf("code = %d, want CodeInvalidParams", res.Error.Code)
	}
	if len(g.subscriptions) != 0 {
		t.Error("a malformed subscribe still narrowed the session")
	}
}
