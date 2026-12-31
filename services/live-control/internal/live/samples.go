package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jmoiron/sqlx"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lukalopusina/webhook-platform/platform/broker"
	"github.com/lukalopusina/webhook-platform/platform/httpx"
	"github.com/lukalopusina/webhook-platform/platform/outbox"
	"github.com/lukalopusina/webhook-platform/platform/webhook"
)

const (
	defaultSamples = 5
	maxSamples     = 200
	// The latest tries are searched among this many of the newest jobs.
	sampleJobs = 2 * maxSamples
	// Messages are read one by one, this many at a time.
	messageReaders = 16
)

// Samples reads the newest records of each place in the data flow, so the
// page can show what they look like. It only reads.
type Samples struct {
	DB        *sqlx.DB
	JetStream jetstream.JetStream // nil in the stage without NATS
	Jobs      bool                // deliveries are jobs of the workers
}

// Filter limits the records; empty fields match everything. NATS messages can
// only be limited in number.
type Filter struct {
	Merchant string
	Status   string
	Event    string // event ID, of deliveries only
	Limit    int
}

// where collects the conditions of a query with their arguments.
type where struct {
	conditions []string
	args       []any
}

// add takes a condition with one %d for the number of its parameter.
func (w *where) add(condition string, arg any) {
	w.args = append(w.args, arg)
	w.conditions = append(w.conditions, fmt.Sprintf(condition, len(w.args)))
}

func (w *where) String() string {
	if len(w.conditions) == 0 {
		return "true"
	}
	return strings.Join(w.conditions, " AND ")
}

// rawJSON is a json or jsonb column, passed on as it is.
type rawJSON []byte

func (r *rawJSON) Scan(src any) error {
	switch v := src.(type) {
	case []byte:
		*r = append(rawJSON{}, v...)
	case string:
		*r = rawJSON(v)
	default:
		return fmt.Errorf("rawJSON: cannot scan %T", src)
	}
	return nil
}

func (r rawJSON) MarshalJSON() ([]byte, error) {
	if !json.Valid(r) { // a message that is not JSON is shown as text
		return json.Marshal(string(r))
	}
	return r, nil
}

// Get returns records of a place, newest first.
func (s *Samples) Get(ctx context.Context, kind string, f Filter) (any, error) {
	ctx, cancel := context.WithTimeout(ctx, sourceTimeout)
	defer cancel()
	switch kind {
	case "orders":
		return s.orders(ctx, f)
	case "outbox":
		return s.outbox(ctx, f)
	case "inbox":
		return s.inbox(ctx, f)
	case "nats":
		if s.JetStream == nil {
			return []messageSample{}, nil
		}
		rows, err := s.messages(ctx, f.Limit)
		if err != nil && !errors.Is(err, context.Canceled) {
			return nil, httpx.NewError(http.StatusServiceUnavailable, "nats_unavailable", "NATS does not answer")
		}
		return rows, err
	case "jobs":
		return s.jobs(ctx, f)
	case "webhooks":
		return s.webhooks(ctx, f)
	}
	return nil, httpx.NewError(http.StatusNotFound, "unknown_sample", "no samples of %q", kind)
}

type orderRow struct {
	ID          string    `db:"id" json:"id"`
	MerchantID  string    `db:"merchant_id" json:"merchant_id"`
	Status      string    `db:"status" json:"status"`
	AmountCents int64     `db:"amount_cents" json:"amount_cents"`
	Currency    string    `db:"currency" json:"currency"`
	Version     int       `db:"version" json:"version"`
	CreatedAt   time.Time `db:"created_at" json:"created_at"`
	UpdatedAt   time.Time `db:"updated_at" json:"updated_at"`
}

// orderSample is a saved order with the request that created it. Requests are
// not stored; this one is put together from the row.
type orderSample struct {
	Request string         `json:"request"`
	Body    map[string]any `json:"body"`
	Order   orderRow       `json:"order"`
}

func (s *Samples) orders(ctx context.Context, f Filter) ([]orderSample, error) {
	var rows []orderRow
	// IDs start with the creation time, so their order is the order in time.
	// With a merchant, the index on merchant and time is the fast way.
	var w where
	order := "id DESC"
	if f.Merchant != "" {
		w.add("merchant_id = $%d", f.Merchant)
		order = "created_at DESC"
	}
	if f.Status != "" {
		w.add("status = $%d", f.Status)
	}
	if err := s.DB.SelectContext(ctx, &rows, `
		SELECT id, merchant_id, status, amount_cents, currency, version, created_at, updated_at
		FROM commerce.orders WHERE `+w.String()+` ORDER BY `+order+` LIMIT `+strconv.Itoa(f.Limit), w.args...); err != nil {
		return nil, fmt.Errorf("sample orders: %w", err)
	}
	out := make([]orderSample, len(rows))
	for i, r := range rows {
		out[i] = orderSample{
			Request: "POST /v1/merchants/" + r.MerchantID + "/orders",
			Body:    map[string]any{"amount_cents": r.AmountCents, "currency": r.Currency},
			Order:   r,
		}
	}
	return out, nil
}

type outboxSample struct {
	Seq         int64          `db:"seq" json:"seq"`
	EventID     string         `db:"event_id" json:"event_id"`
	Subject     string         `db:"subject" json:"subject"`
	Payload     rawJSON        `db:"payload" json:"payload"`
	Headers     outbox.Headers `db:"headers" json:"headers"`
	CreatedAt   time.Time      `db:"created_at" json:"created_at"`
	PublishedAt *time.Time     `db:"published_at" json:"published_at"`
}

func (s *Samples) outbox(ctx context.Context, f Filter) ([]outboxSample, error) {
	var w where
	if f.Merchant != "" {
		w.add("payload->>'merchant_id' = $%d", f.Merchant)
	}
	switch f.Status {
	case "waiting":
		w.conditions = append(w.conditions, "published_at IS NULL")
	case "published":
		w.conditions = append(w.conditions, "published_at IS NOT NULL")
	}
	rows := []outboxSample{}
	if err := s.DB.SelectContext(ctx, &rows, `
		SELECT seq, event_id, subject, payload, headers, created_at, published_at
		FROM commerce.outbox WHERE `+w.String()+` ORDER BY seq DESC LIMIT `+strconv.Itoa(f.Limit), w.args...); err != nil {
		return nil, fmt.Errorf("sample outbox: %w", err)
	}
	return rows, nil
}

type inboxSample struct {
	MessageID       string     `db:"message_id" json:"message_id"`
	Consumer        string     `db:"consumer" json:"consumer"`
	ReceivedAt      time.Time  `db:"received_at" json:"received_at"`
	Duplicates      int        `db:"duplicates" json:"duplicates"`
	LastDuplicateAt *time.Time `db:"last_duplicate_at" json:"last_duplicate_at"`
	// From the recorded event; the inbox itself keeps only the ID.
	EventType  string `db:"event_type" json:"event_type"`
	MerchantID string `db:"merchant_id" json:"merchant_id"`
}

func (s *Samples) inbox(ctx context.Context, f Filter) ([]inboxSample, error) {
	var w where
	if f.Merchant != "" {
		w.add("ev.merchant_id = $%d", f.Merchant)
	}
	if f.Status == "repeated" {
		w.conditions = append(w.conditions, "i.duplicates > 0")
	}
	rows := []inboxSample{}
	if err := s.DB.SelectContext(ctx, &rows, `
		SELECT i.message_id, i.consumer, i.received_at, i.duplicates, i.last_duplicate_at,
		       ev.type AS event_type, ev.merchant_id
		FROM webhooks.inbox i JOIN webhooks.events ev ON ev.id = i.message_id
		WHERE `+w.String()+` ORDER BY i.received_at DESC LIMIT `+strconv.Itoa(f.Limit), w.args...); err != nil {
		return nil, fmt.Errorf("sample inbox: %w", err)
	}
	return rows, nil
}

type messageSample struct {
	StreamSeq uint64            `json:"stream_seq"`
	Subject   string            `json:"subject"`
	Headers   map[string]string `json:"headers"`
	Data      rawJSON           `json:"data"`
	StoredAt  time.Time         `json:"stored_at"`
	// Delivered tells whether the dispatcher has received the message.
	Delivered bool `json:"delivered"`
}

// messages reads the end of the stream by sequence number, which does not
// affect the dispatcher's consumer.
func (s *Samples) messages(ctx context.Context, limit int) ([]messageSample, error) {
	stream, err := s.JetStream.Stream(ctx, broker.Stream)
	if err != nil {
		return nil, err
	}
	var delivered uint64
	switch con, err := stream.Consumer(ctx, broker.Consumer); {
	case err == nil:
		delivered = con.CachedInfo().Delivered.Stream
	case !errors.Is(err, jetstream.ErrConsumerNotFound):
		return nil, err
	}
	state := stream.CachedInfo().State
	n := min(uint64(limit), state.Msgs)
	found := make([]*messageSample, n)
	errs := make([]error, messageReaders)
	var wg sync.WaitGroup
	for r := range uint64(messageReaders) {
		wg.Go(func() {
			for i := r; i < n && errs[r] == nil; i += messageReaders {
				found[i], errs[r] = readMessage(ctx, stream, state.LastSeq-i, delivered)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	rows := []messageSample{}
	for _, m := range found {
		if m != nil {
			rows = append(rows, *m)
		}
	}
	return rows, nil
}

// readMessage returns nil when the message no longer exists.
func readMessage(ctx context.Context, stream jetstream.Stream, seq, delivered uint64) (*messageSample, error) {
	m, err := stream.GetMsg(ctx, seq)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h := map[string]string{}
	for k := range m.Header {
		h[k] = m.Header.Get(k)
	}
	return &messageSample{
		StreamSeq: m.Sequence, Subject: m.Subject, Headers: h, Data: m.Data, StoredAt: m.Time, Delivered: seq <= delivered,
	}, nil
}

type jobSample struct {
	ID             string     `db:"id" json:"id"`
	EventID        string     `db:"event_id" json:"event_id"`
	EventType      string     `db:"event_type" json:"event_type"`
	EndpointID     string     `db:"endpoint_id" json:"endpoint_id"`
	EndpointURL    string     `db:"endpoint_url" json:"endpoint_url"`
	MerchantID     string     `db:"merchant_id" json:"merchant_id"`
	Status         string     `db:"status" json:"status"`
	AttemptCount   int        `db:"attempt_count" json:"attempt_count"`
	NextAttemptAt  *time.Time `db:"next_attempt_at" json:"next_attempt_at"`
	LeaseOwner     *string    `db:"lease_owner" json:"lease_owner"`
	LastStatusCode *int       `db:"last_status_code" json:"last_status_code"`
	LastError      *string    `db:"last_error" json:"last_error"`
	CreatedAt      time.Time  `db:"created_at" json:"created_at"`
	CompletedAt    *time.Time `db:"completed_at" json:"completed_at"`
}

// jobs returns the deliveries. As jobs, the open ones come first, the next one
// due on top, followed by the newest finished ones; else simply the newest.
func (s *Samples) jobs(ctx context.Context, f Filter) ([]jobSample, error) {
	rows := []jobSample{}
	find := func(condition, order string, limit int) error {
		var w where
		w.conditions = []string{condition}
		if f.Merchant != "" {
			w.add("merchant_id = $%d", f.Merchant)
		}
		if f.Status != "" {
			w.add("status = $%d", f.Status)
		}
		if f.Event != "" {
			w.add("event_id = $%d", f.Event)
		}
		var found []jobSample
		if err := s.DB.SelectContext(ctx, &found, `
			SELECT d.id, d.event_id, ev.type AS event_type, d.endpoint_id, ep.url AS endpoint_url, d.merchant_id, d.status,
			       d.attempt_count, d.next_attempt_at, d.lease_owner, d.last_status_code, d.last_error, d.created_at, d.completed_at
			FROM (SELECT * FROM webhooks.deliveries WHERE `+w.String()+` ORDER BY `+order+` LIMIT `+strconv.Itoa(limit)+`) d
			JOIN webhooks.events ev ON ev.id = d.event_id
			JOIN webhooks.endpoints ep ON ep.id = d.endpoint_id
			ORDER BY d.`+order, w.args...); err != nil {
			return fmt.Errorf("sample deliveries: %w", err)
		}
		rows = append(rows, found...)
		return nil
	}
	if !s.Jobs {
		err := find("true", "created_at DESC", f.Limit)
		return rows, err
	}
	if err := find("status IN ('pending', 'retrying')", "next_attempt_at", f.Limit); err != nil || len(rows) == f.Limit {
		return rows, err
	}
	err := find("completed_at IS NOT NULL", "completed_at DESC", f.Limit-len(rows))
	return rows, err
}

type webhookSample struct {
	Request    string            `json:"request"`
	Headers    map[string]string `json:"headers"`
	Body       rawJSON           `json:"body"`
	MerchantID string            `json:"merchant_id"`
	Attempt    webhook.Attempt   `json:"attempt"`
}

// webhooks returns the latest tries with their requests, put together from
// the stored event and job. The signature is not stored.
func (s *Samples) webhooks(ctx context.Context, f Filter) ([]webhookSample, error) {
	var rows []struct {
		DeliveryID   string    `db:"delivery_id"`
		MerchantID   string    `db:"merchant_id"`
		URL          string    `db:"url"`
		Payload      rawJSON   `db:"payload"`
		Number       int       `db:"attempt_number"`
		StartedAt    time.Time `db:"started_at"`
		DurationMS   float64   `db:"duration_ms"`
		StatusCode   int       `db:"status_code"`
		Error        string    `db:"error"`
		ResponseBody string    `db:"response_body"`
	}
	filter, args := "", []any{f.Limit, sampleJobs}
	if f.Merchant != "" {
		filter, args = "AND merchant_id = $3", append(args, f.Merchant)
	}
	if err := s.DB.SelectContext(ctx, &rows, `
		SELECT a.delivery_id, d.merchant_id, e.url, ev.payload, a.attempt_number, a.started_at, a.duration_ms,
		       COALESCE(a.status_code, 0) AS status_code, COALESCE(a.error, '') AS error,
		       COALESCE(a.response_body, '') AS response_body
		FROM (SELECT id, event_id, endpoint_id, merchant_id FROM webhooks.deliveries
		      WHERE attempt_count > 0 `+filter+` ORDER BY created_at DESC LIMIT $2) d
		JOIN webhooks.delivery_attempts a ON a.delivery_id = d.id
		JOIN webhooks.endpoints e ON e.id = d.endpoint_id
		JOIN webhooks.events ev ON ev.id = d.event_id
		ORDER BY a.started_at DESC LIMIT $1`, args...); err != nil {
		return nil, fmt.Errorf("sample webhooks: %w", err)
	}
	out := make([]webhookSample, len(rows))
	for i, r := range rows {
		out[i] = webhookSample{
			Request: "POST " + r.URL,
			Headers: map[string]string{
				"content-type":          "application/json",
				webhook.HeaderID:        r.DeliveryID,
				webhook.HeaderTimestamp: strconv.FormatInt(r.StartedAt.Unix(), 10),
				webhook.HeaderAttempt:   strconv.Itoa(r.Number),
			},
			Body:       r.Payload,
			MerchantID: r.MerchantID,
			Attempt: webhook.Attempt{
				Number: r.Number, StartedAt: r.StartedAt, DurationMS: r.DurationMS,
				StatusCode: r.StatusCode, Error: r.Error, ResponseBody: r.ResponseBody,
			},
		}
	}
	return out, nil
}
