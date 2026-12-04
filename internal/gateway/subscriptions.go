package gateway

import (
	"encoding/json"

	"github.com/dinstein/agent-hub/internal/mcp"
)

// producedNotifications is what this gateway ever sends UPSTREAM.
//
// One method, and the list exists so the honoured filter can be intersected
// with reality rather than with the protocol's full vocabulary — a client
// told it is subscribed to prompts/list_changed would wait forever, since
// nothing here produces one. internal/httpbridge keeps the same set for the
// same reason and test/buildrules holds the three of them together
// (TestCarriedNotificationsMatchTheGateway).
var producedNotifications = map[string]bool{
	mcp.NotificationToolsListChanged: true,
}

// stdioSubscription keeps the request ID and the accepted filter until the
// client cancels or the server completes the original request.
type stdioSubscription struct {
	id     mcp.ID
	filter mcp.SubscriptionFilter
}

func (g *gateway) handleSubscriptionsListen(req *mcp.Request) {
	var params mcp.SubscriptionsListenParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		g.reply(mcp.NewErrorResponse(req.ID, &mcp.Error{
			Code: mcp.CodeInvalidParams, Message: "subscriptions/listen params could not be read",
		}))
		return
	}
	if params.Meta == nil || params.Meta.ProtocolVersion != mcp.Version2026 {
		g.reply(mcp.NewErrorResponse(req.ID, &mcp.Error{
			Code: mcp.CodeInvalidParams, Message: "subscriptions/listen requires modern request metadata",
		}))
		return
	}
	honoured := honouredFilter(params.Notifications)
	ack, err := json.Marshal(mcp.SubscriptionsAcknowledgedParams{
		Notifications: honoured,
		Meta:          &mcp.NotificationMeta{SubscriptionID: req.ID},
	})
	if err != nil {
		g.reply(mcp.NewErrorResponse(req.ID, &mcp.Error{
			Code: mcp.CodeInternalError, Message: "the subscription could not be acknowledged",
		}))
		return
	}

	// Serialize writes with delivery and cancel. Every subscription's first
	// frame is its acknowledgment, and no frame follows its cancellation.
	g.subscriptionMu.Lock()
	defer g.subscriptionMu.Unlock()
	if _, exists := g.subscriptions[req.ID.Key()]; exists {
		return // request IDs cannot be reused while their requests are active
	}
	g.reply(mcp.NewNotification(mcp.NotificationSubscriptionsAcknowledged, ack))
	if g.subscriptions == nil {
		g.subscriptions = make(map[string]stdioSubscription)
	}
	g.subscriptions[req.ID.Key()] = stdioSubscription{id: req.ID, filter: honoured}
}

// honouredFilter intersects the requested types with what this gateway
// produces. Individual resource subscriptions are omitted.
func honouredFilter(req mcp.SubscriptionFilter) mcp.SubscriptionFilter {
	return mcp.SubscriptionFilter{
		ToolsListChanged:     req.ToolsListChanged && producedNotifications[mcp.NotificationToolsListChanged],
		PromptsListChanged:   req.PromptsListChanged && producedNotifications[mcp.NotificationPromptsListChanged],
		ResourcesListChanged: req.ResourcesListChanged && producedNotifications[mcp.NotificationResourcesListChanged],
	}
}

func (g *gateway) notifyToolsChanged() {
	if g.takeHTTPArgumentHeaders != nil || !g.statelessSession() {
		// The in-process gateway feeds an HTTP fan-out, which supplies its
		// own per-stream filter and metadata. Legacy stdio sends inline.
		g.reply(mcp.NewNotification(mcp.NotificationToolsListChanged, nil))
		return
	}

	g.subscriptionMu.Lock()
	defer g.subscriptionMu.Unlock()
	for _, sub := range g.subscriptions {
		if sub.filter.ToolsListChanged {
			raw, err := json.Marshal(struct {
				Meta mcp.NotificationMeta `json:"_meta"`
			}{Meta: mcp.NotificationMeta{SubscriptionID: sub.id}})
			if err != nil {
				g.log.Warn("could not encode subscription event", "error", err)
				continue
			}
			g.reply(mcp.NewNotification(mcp.NotificationToolsListChanged, raw))
		}
	}
}

func (g *gateway) cancelSubscription(id mcp.ID) bool {
	g.subscriptionMu.Lock()
	defer g.subscriptionMu.Unlock()
	if _, ok := g.subscriptions[id.Key()]; !ok {
		return false
	}
	delete(g.subscriptions, id.Key())
	g.ledgerFinishCancelled(id)
	return true
}

func (g *gateway) closeSubscriptions() {
	g.subscriptionMu.Lock()
	defer g.subscriptionMu.Unlock()
	for key, sub := range g.subscriptions {
		delete(g.subscriptions, key)
		res, err := json.Marshal(struct {
			ResultType string               `json:"resultType"`
			Meta       mcp.NotificationMeta `json:"_meta"`
		}{ResultType: mcp.ResultTypeComplete, Meta: mcp.NotificationMeta{SubscriptionID: sub.id}})
		if err != nil {
			g.log.Warn("could not encode subscription completion", "error", err)
			continue
		}
		g.reply(mcp.NewResponse(sub.id, res))
	}
}
