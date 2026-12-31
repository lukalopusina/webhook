// Package api is the HTTP interface of the commerce API: merchants, webhook
// endpoints, orders, and delivery history.
package api

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/labstack/echo/v5"
	"github.com/nats-io/nats.go"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/db"
	"github.com/lukalopusina/webhook-platform/platform/event"
	"github.com/lukalopusina/webhook-platform/platform/fault"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/logging"
	"github.com/lukalopusina/webhook-platform/platform/mode"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
	"github.com/lukalopusina/webhook-platform/services/commerce-api/internal/commerce"
	"github.com/lukalopusina/webhook-platform/services/commerce-api/internal/publish"
)

type Server struct {
	DB           *sqlx.DB
	NATS         *nats.Conn // nil when the pipeline mode does not use the broker
	Commerce     *commerce.Store
	Webhooks     *webhook.Store
	Pipeline     publish.Publisher
	PipelineMode string
	Auth         *Auth
	Guard        *webhook.Guard // allowed endpoint URLs (server-side request forgery)
	Log          *zap.Logger
}

func (s *Server) Routes() *echo.Echo {
	e := httpx.New(s.Log)
	httpx.Health(e)
	e.GET("/readyz", s.ready)

	v1 := e.Group("/v1")
	v1.GET("/config", s.config)
	op := v1.Group("", s.Auth.RequireOperator)
	op.GET("/merchants", s.listMerchants)
	op.POST("/merchants", s.createMerchant)
	op.GET("/deliveries", s.listAllDeliveries)
	op.GET("/stats/events", s.eventStats)

	m := v1.Group("/merchants/:merchantID", s.loadMerchant)
	m.GET("", s.getMerchant)
	m.POST("/api-key", s.issueAPIKey)
	m.GET("/endpoints", s.listEndpoints)
	m.POST("/endpoints", s.createEndpoint)
	m.PATCH("/endpoints/:endpointID", s.updateEndpoint)
	m.GET("/orders", s.listOrders)
	m.POST("/orders", s.createOrder)
	m.POST("/orders/:orderID/:action", s.transitionOrder)
	m.GET("/events", s.listEvents)
	m.GET("/deliveries", s.listMerchantDeliveries)
	m.GET("/deliveries/:deliveryID", s.getDelivery)
	m.POST("/deliveries/:deliveryID/replay", s.replayDelivery)
	return e
}

func (s *Server) ready(c *echo.Context) error {
	ctx, cancel := context.WithTimeout(c.Request().Context(), 2*time.Second)
	defer cancel()
	if err := s.DB.PingContext(ctx); err != nil {
		return httpx.NewError(http.StatusServiceUnavailable, "not_ready", "database: %v", err)
	}
	if s.NATS != nil && !s.NATS.IsConnected() {
		return httpx.NewError(http.StatusServiceUnavailable, "not_ready", "nats: %s", s.NATS.Status())
	}
	return c.NoContent(http.StatusNoContent)
}

// eventStats compares events committed by the commerce domain with events the
// webhook domain has recorded. Every order change bumps orders.version and
// emits exactly one event, so the sum of versions is the expected count. A
// gap that persists after the pipeline drained means lost events. In outbox
// modes, outbox_pending counts events committed but not yet published: they
// are delayed, not lost. In inbox modes, inbox_duplicates counts copies of
// already accepted events that the dispatcher recognised (within retention).
func (s *Server) eventStats(c *echo.Context) error {
	var st struct {
		Committed       int64 `db:"committed" json:"committed"`
		Recorded        int64 `db:"recorded" json:"recorded"`
		Missing         int64 `db:"missing" json:"missing"`
		OutboxPending   int64 `db:"outbox_pending" json:"outbox_pending"`
		InboxDuplicates int64 `db:"inbox_duplicates" json:"inbox_duplicates"`
	}
	err := s.DB.GetContext(c.Request().Context(), &st, `
		SELECT c.n AS committed, r.n AS recorded, c.n - r.n AS missing, o.n AS outbox_pending,
		       i.n AS inbox_duplicates
		FROM (SELECT COALESCE(sum(version), 0)::bigint AS n FROM commerce.orders) c,
		     (SELECT count(*) AS n FROM webhooks.events) r,
		     (SELECT count(*) AS n FROM commerce.outbox WHERE published_at IS NULL) o,
		     (SELECT COALESCE(sum(duplicates), 0)::bigint AS n FROM webhooks.inbox) i`)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, st)
}

func (s *Server) config(c *echo.Context) error {
	return c.JSON(http.StatusOK, map[string]any{
		"pipeline_mode": s.PipelineMode,
		"event_types":   event.Types,
		"order_actions": commerce.Actions(),
	})
}

const merchantKey = "merchant"

// loadMerchant authenticates every merchant-scoped route and resolves
// :merchantID, so a handler never touches another tenant's data. A merchant
// key for another (or no) merchant gets 403 rather than 404, so a merchant
// cannot learn which merchant IDs exist.
func (s *Server) loadMerchant(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		tok := bearer(c)
		if tok == "" {
			return unauthenticated(c)
		}
		operator := s.Auth.isOperator(tok)
		m, err := s.Commerce.GetMerchant(c.Request().Context(), c.Param("merchantID"))
		switch {
		case errors.Is(err, db.ErrNotFound) && operator:
			return httpx.NewError(http.StatusNotFound, "merchant_not_found", "merchant %q not found", c.Param("merchantID"))
		case errors.Is(err, db.ErrNotFound):
			return forbidden()
		case err != nil:
			return err
		case !operator && !merchantKeyMatches(tok, m.APIKeyHash):
			return forbidden()
		}
		c.Set(merchantKey, m)
		return next(c)
	}
}

func merchantOf(c *echo.Context) commerce.Merchant {
	return c.Get(merchantKey).(commerce.Merchant)
}

func list[T any](c *echo.Context, items []T, err error) error {
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"data": items})
}

func (s *Server) listMerchants(c *echo.Context) error {
	ms, err := s.Commerce.ListMerchants(c.Request().Context())
	return list(c, ms, err)
}

func (s *Server) createMerchant(c *echo.Context) error {
	var req struct {
		Name string `json:"name"`
	}
	if err := httpx.DecodeJSON(c, &req); err != nil {
		return err
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 200 {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_name", "name is required (max 200 characters)")
	}
	key, hash, err := NewAPIKey()
	if err != nil {
		return err
	}
	m, err := s.Commerce.CreateMerchant(c.Request().Context(), req.Name, hash)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, merchantWithKey{Merchant: m, APIKey: key})
}

// merchantWithKey is the only response that contains the API key.
type merchantWithKey struct {
	commerce.Merchant
	APIKey string `json:"api_key"`
}

// issueAPIKey replaces the merchant's API key (rotation, or a first key for
// merchants created before keys existed) and returns the new one.
func (s *Server) issueAPIKey(c *echo.Context) error {
	m := merchantOf(c)
	key, hash, err := NewAPIKey()
	if err != nil {
		return err
	}
	if err := s.Commerce.SetAPIKeyHash(c.Request().Context(), m.ID, hash); err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, merchantWithKey{Merchant: m, APIKey: key})
}

func (s *Server) getMerchant(c *echo.Context) error {
	return c.JSON(http.StatusOK, merchantOf(c))
}

func (s *Server) listEndpoints(c *echo.Context) error {
	eps, err := s.Webhooks.ListEndpoints(c.Request().Context(), merchantOf(c).ID)
	return list(c, eps, err)
}

func (s *Server) createEndpoint(c *echo.Context) error {
	var req struct {
		URL         string   `json:"url"`
		Description string   `json:"description"`
		EventTypes  []string `json:"event_types"`
	}
	if err := httpx.DecodeJSON(c, &req); err != nil {
		return err
	}
	u, err := s.Guard.CheckURL(c.Request().Context(), req.URL)
	if err != nil {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_url", "%s", err.Error())
	}
	if len(req.EventTypes) == 0 {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_event_types", "subscribe to at least one event type")
	}
	for _, t := range req.EventTypes {
		if !event.IsKnownType(t) {
			return httpx.NewError(http.StatusUnprocessableEntity, "invalid_event_types", "unknown event type %q", t)
		}
	}
	secret, err := webhook.NewSecret()
	if err != nil {
		return err
	}
	ep, err := s.Webhooks.CreateEndpoint(c.Request().Context(), webhook.Endpoint{
		MerchantID:  merchantOf(c).ID,
		URL:         u.String(),
		Description: strings.TrimSpace(req.Description),
		Secret:      secret,
		EventTypes:  dedupe(req.EventTypes),
	})
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, ep)
}

func (s *Server) updateEndpoint(c *echo.Context) error {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := httpx.DecodeJSON(c, &req); err != nil {
		return err
	}
	if req.Enabled == nil {
		return httpx.NewError(http.StatusUnprocessableEntity, "nothing_to_update", "only \"enabled\" can be updated")
	}
	ep, err := s.Webhooks.SetEndpointEnabled(c.Request().Context(), merchantOf(c).ID, c.Param("endpointID"), *req.Enabled)
	if errors.Is(err, db.ErrNotFound) {
		return httpx.NewError(http.StatusNotFound, "endpoint_not_found", "endpoint not found")
	}
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, ep)
}

func (s *Server) listOrders(c *echo.Context) error {
	orders, err := s.Commerce.ListOrders(c.Request().Context(), merchantOf(c).ID, httpx.QueryInt(c, "limit", 50, 1, 500))
	return list(c, orders, err)
}

var currencyRe = regexp.MustCompile(`^[A-Z]{3}$`)

type orderResponse struct {
	Order    commerce.Order `json:"order"`
	Event    event.Event    `json:"event"`
	Webhooks publish.Result `json:"webhooks"`
}

func (s *Server) createOrder(c *echo.Context) error {
	var req struct {
		AmountCents int64  `json:"amount_cents"`
		Currency    string `json:"currency"`
	}
	if err := httpx.DecodeJSON(c, &req); err != nil {
		return err
	}
	if req.AmountCents < 0 || !currencyRe.MatchString(req.Currency) {
		return httpx.NewError(http.StatusUnprocessableEntity, "invalid_order",
			"amount_cents must be >= 0 and currency a 3-letter uppercase code")
	}
	order, e, err := s.Commerce.CreateOrder(c.Request().Context(), merchantOf(c).ID, req.AmountCents, req.Currency)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusCreated, orderResponse{Order: order, Event: e, Webhooks: s.publish(c, e)})
}

func (s *Server) transitionOrder(c *echo.Context) error {
	order, e, err := s.Commerce.Transition(c.Request().Context(), merchantOf(c).ID, c.Param("orderID"), c.Param("action"))
	var invalid *commerce.InvalidTransitionError
	switch {
	case errors.Is(err, commerce.ErrUnknownAction):
		return httpx.NewError(http.StatusNotFound, "unknown_action", "unknown order action %q", c.Param("action"))
	case errors.Is(err, db.ErrNotFound):
		return httpx.NewError(http.StatusNotFound, "order_not_found", "order not found")
	case errors.As(err, &invalid):
		return httpx.NewError(http.StatusConflict, "invalid_transition", "%s", invalid.Error())
	case err != nil:
		return err
	}
	return c.JSON(http.StatusOK, orderResponse{Order: order, Event: e, Webhooks: s.publish(c, e)})
}

// publish hands the committed event to the pipeline. The business change is
// already committed, so a pipeline failure is reported in the response but
// does not fail the request; in sync and async-direct modes that event is
// simply lost, which is the weakness the outbox stage removes.
func (s *Server) publish(c *echo.Context, e event.Event) publish.Result {
	fault.Crash(fault.AfterDBCommit)
	// Deliveries are finished and recorded even if the client disconnects.
	res, err := s.Pipeline.Publish(context.WithoutCancel(c.Request().Context()), e)
	if err != nil {
		logging.WithTrace(c.Request().Context(), s.Log).Error("publish event", zap.String("event_id", e.ID), zap.String("event_type", e.Type),
			zap.String("mode", s.PipelineMode), zap.Error(err))
		res.Status = publish.StatusFailed
		res.Error = "event was not published"
	}
	return res
}

func (s *Server) listEvents(c *echo.Context) error {
	events, err := s.Webhooks.ListEvents(c.Request().Context(), merchantOf(c).ID, httpx.QueryInt(c, "limit", 50, 1, 500))
	return list(c, events, err)
}

func (s *Server) listMerchantDeliveries(c *echo.Context) error {
	return s.writeDeliveries(c, merchantOf(c).ID)
}

// listAllDeliveries is the operator view across merchants used by the dashboard.
func (s *Server) listAllDeliveries(c *echo.Context) error {
	return s.writeDeliveries(c, c.QueryParam("merchant_id"))
}

func (s *Server) writeDeliveries(c *echo.Context, merchantID string) error {
	ds, err := s.Webhooks.ListDeliveries(c.Request().Context(), webhook.DeliveryFilter{
		MerchantID: merchantID,
		Status:     c.QueryParam("status"),
		Limit:      httpx.QueryInt(c, "limit", 50, 1, 500),
	})
	return list(c, ds, err)
}

func (s *Server) getDelivery(c *echo.Context) error {
	d, err := s.Webhooks.GetDelivery(c.Request().Context(), merchantOf(c).ID, c.Param("deliveryID"))
	if errors.Is(err, db.ErrNotFound) {
		return httpx.NewError(http.StatusNotFound, "delivery_not_found", "delivery not found")
	}
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, d)
}

// replayDelivery schedules a terminally failed delivery again. Only delivery
// workers (stage 5) send scheduled deliveries.
func (s *Server) replayDelivery(c *echo.Context) error {
	if !mode.UsesJobs(s.PipelineMode) {
		return httpx.NewError(http.StatusConflict, "replay_unavailable",
			"replay needs PIPELINE_MODE=%s, the running mode is %s", mode.DurableJobs, s.PipelineMode)
	}
	ctx := c.Request().Context()
	err := s.Webhooks.ReplayDelivery(ctx, merchantOf(c).ID, c.Param("deliveryID"))
	switch {
	case errors.Is(err, db.ErrNotFound):
		return httpx.NewError(http.StatusNotFound, "delivery_not_found", "delivery not found")
	case errors.Is(err, webhook.ErrNotReplayable):
		return httpx.NewError(http.StatusConflict, "not_replayable", "%s", err.Error())
	case err != nil:
		return err
	}
	d, err := s.Webhooks.GetDelivery(ctx, merchantOf(c).ID, c.Param("deliveryID"))
	if err != nil {
		return err
	}
	return c.JSON(http.StatusAccepted, d)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
