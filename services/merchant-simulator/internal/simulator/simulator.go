// Package simulator implements synthetic merchant webhook receivers. Each
// receiver has a behaviour profile (latency, failures, rate limit, hang) and
// records what it received independently of the sender, so experiments can
// count lost and duplicate deliveries from the receiver's point of view.
package simulator

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"sync"
	"time"
)

type Config struct {
	Profile            string  `json:"profile"`
	LatencyMinMS       int     `json:"latency_min_ms"`
	LatencyMaxMS       int     `json:"latency_max_ms"`
	FailureRate        float64 `json:"failure_rate"`
	FailureStatus      int     `json:"failure_status"`
	RateLimitPerSecond int     `json:"rate_limit_per_second"`
	RetryAfterSeconds  int     `json:"retry_after_seconds"`
	Hang               bool    `json:"hang"`
	Secret             string  `json:"secret,omitempty"`
}

// Presets mirror the merchant types in the thesis plan. RetryAfterSeconds is
// sent with 429 responses; 0 sends none.
var Presets = map[string]Config{
	"healthy":      {Profile: "healthy", LatencyMinMS: 20, LatencyMaxMS: 50, FailureStatus: 500, RetryAfterSeconds: 1},
	"slow":         {Profile: "slow", LatencyMinMS: 1000, LatencyMaxMS: 3000, FailureStatus: 500, RetryAfterSeconds: 1},
	"unstable":     {Profile: "unstable", LatencyMinMS: 20, LatencyMaxMS: 50, FailureRate: 0.3, FailureStatus: 500, RetryAfterSeconds: 1},
	"down":         {Profile: "down", FailureRate: 1, FailureStatus: 503, RetryAfterSeconds: 1},
	"timeout":      {Profile: "timeout", Hang: true, FailureStatus: 500, RetryAfterSeconds: 1},
	"rate-limited": {Profile: "rate-limited", LatencyMinMS: 20, LatencyMaxMS: 50, RateLimitPerSecond: 5, FailureStatus: 500, RetryAfterSeconds: 1},
}

// ConfigPatch updates a receiver. A profile resets the behaviour to that
// preset first; the remaining fields then override individual values.
type ConfigPatch struct {
	Profile            *string  `json:"profile"`
	LatencyMinMS       *int     `json:"latency_min_ms"`
	LatencyMaxMS       *int     `json:"latency_max_ms"`
	FailureRate        *float64 `json:"failure_rate"`
	FailureStatus      *int     `json:"failure_status"`
	RateLimitPerSecond *int     `json:"rate_limit_per_second"`
	RetryAfterSeconds  *int     `json:"retry_after_seconds"`
	Hang               *bool    `json:"hang"`
	Secret             *string  `json:"secret"`
}

func (p ConfigPatch) apply(c Config) (Config, error) {
	if p.Profile != nil {
		preset, ok := Presets[*p.Profile]
		if !ok {
			return c, fmt.Errorf("%w: unknown profile %q", ErrInvalidConfig, *p.Profile)
		}
		preset.Secret = c.Secret
		c = preset
	}
	custom := false
	set := func(dst *int, src *int) {
		if src != nil {
			*dst, custom = *src, true
		}
	}
	set(&c.LatencyMinMS, p.LatencyMinMS)
	set(&c.LatencyMaxMS, p.LatencyMaxMS)
	set(&c.FailureStatus, p.FailureStatus)
	set(&c.RateLimitPerSecond, p.RateLimitPerSecond)
	set(&c.RetryAfterSeconds, p.RetryAfterSeconds)
	if p.FailureRate != nil {
		c.FailureRate, custom = *p.FailureRate, true
	}
	if p.Hang != nil {
		c.Hang, custom = *p.Hang, true
	}
	if p.Secret != nil {
		c.Secret = *p.Secret
	}
	if custom && p.Profile == nil && !matchesPreset(c) {
		c.Profile = "custom"
	}

	switch {
	case c.LatencyMinMS < 0 || c.LatencyMaxMS < c.LatencyMinMS:
		return c, fmt.Errorf("%w: latency must satisfy 0 <= min <= max", ErrInvalidConfig)
	case c.FailureRate < 0 || c.FailureRate > 1:
		return c, fmt.Errorf("%w: failure_rate must be between 0 and 1", ErrInvalidConfig)
	case c.FailureStatus < 400 || c.FailureStatus > 599:
		return c, fmt.Errorf("%w: failure_status must be a 4xx or 5xx code", ErrInvalidConfig)
	case c.RateLimitPerSecond < 0:
		return c, fmt.Errorf("%w: rate_limit_per_second must be >= 0", ErrInvalidConfig)
	case c.RetryAfterSeconds < 0:
		return c, fmt.Errorf("%w: retry_after_seconds must be >= 0", ErrInvalidConfig)
	}
	return c, nil
}

var ErrInvalidConfig = errors.New("invalid receiver config")

// matchesPreset reports whether c still has exactly the values of its named preset.
func matchesPreset(c Config) bool {
	preset, ok := Presets[c.Profile]
	preset.Secret = c.Secret
	return ok && preset == c
}

type Stats struct {
	Requests          int64 `json:"requests"`
	Accepted          int64 `json:"accepted"`
	Rejected          int64 `json:"rejected"`
	RateLimited       int64 `json:"rate_limited"`
	Duplicates        int64 `json:"duplicates"`
	InvalidSignatures int64 `json:"invalid_signatures"`
	// Effects counts unique webhook IDs accepted, i.e. business effects applied
	// by an idempotent receiver.
	Effects int64 `json:"effects"`
}

type Received struct {
	WebhookID      string    `json:"webhook_id"`
	Attempt        int       `json:"attempt,omitempty"`
	EventID        string    `json:"event_id"`
	EventType      string    `json:"event_type"`
	ReceivedAt     time.Time `json:"received_at"`
	Status         int       `json:"status"`
	LatencyMS      int       `json:"latency_ms"`
	Duplicate      bool      `json:"duplicate"`
	SignatureValid *bool     `json:"signature_valid"`
}

type ReceiverView struct {
	Name     string     `json:"name"`
	Config   Config     `json:"config"`
	Stats    Stats      `json:"stats"`
	Received []Received `json:"received,omitempty"`
}

type receiver struct {
	cfg      Config
	stats    Stats
	accepted map[string]struct{}
	history  []Received // ring buffer, newest at (next-1)
	next     int
	full     bool

	windowStart time.Time
	windowCount int
}

// Simulator holds all receivers. Unknown receivers are created on first use;
// a receiver named after a preset (e.g. "slow") starts with that preset.
// Configs (including signing secrets) are persisted to stateFile when set, so
// a restart keeps receivers in line with the endpoints stored by the platform.
// Statistics and history are deliberately not persisted; the optional
// receipt log (OpenReceipts) is the durable record of what arrived.
type Simulator struct {
	mu          sync.Mutex
	receivers   map[string]*receiver
	historySize int
	stateFile   string
	receipts    *receiptLog
}

func New(historySize int) *Simulator {
	return &Simulator{receivers: map[string]*receiver{}, historySize: historySize}
}

// LoadState restores receiver configs from path and keeps saving them there.
// A missing file is not an error.
func (s *Simulator) LoadState(path string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stateFile = path
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var configs map[string]Config
	if err := json.Unmarshal(b, &configs); err != nil {
		return 0, fmt.Errorf("parse %s: %w", path, err)
	}
	for name, cfg := range configs {
		s.get(name).cfg = cfg
	}
	return len(configs), nil
}

// saveLocked writes all configs atomically. Callers hold s.mu.
func (s *Simulator) saveLocked() error {
	if s.stateFile == "" {
		return nil
	}
	configs := make(map[string]Config, len(s.receivers))
	for name, r := range s.receivers {
		configs[name] = r.cfg
	}
	b, err := json.MarshalIndent(configs, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.stateFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.stateFile)
}

func (s *Simulator) get(name string) *receiver {
	r, ok := s.receivers[name]
	if !ok {
		cfg, ok := Presets[name]
		if !ok {
			cfg = Presets["healthy"]
		}
		r = &receiver{cfg: cfg, accepted: map[string]struct{}{}, history: make([]Received, s.historySize)}
		s.receivers[name] = r
	}
	return r
}

// Admit applies the rate limit and returns the receiver's current config.
func (s *Simulator) Admit(name string, now time.Time) (Config, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.get(name)
	r.stats.Requests++
	if r.cfg.RateLimitPerSecond == 0 {
		return r.cfg, true
	}
	if now.Sub(r.windowStart) >= time.Second {
		r.windowStart, r.windowCount = now, 0
	}
	r.windowCount++
	return r.cfg, r.windowCount <= r.cfg.RateLimitPerSecond
}

// Decide picks the latency and response status for a request.
func Decide(cfg Config) (latency time.Duration, status int) {
	ms := cfg.LatencyMinMS
	if cfg.LatencyMaxMS > cfg.LatencyMinMS {
		ms += rand.IntN(cfg.LatencyMaxMS - cfg.LatencyMinMS + 1)
	}
	status = 200
	if cfg.FailureRate > 0 && rand.Float64() < cfg.FailureRate {
		status = cfg.FailureStatus
	}
	return time.Duration(ms) * time.Millisecond, status
}

// Record stores the outcome of a request and reports whether it was a
// duplicate of an already accepted webhook ID.
func (s *Simulator) Record(name string, rec Received) Received {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.get(name)
	_, rec.Duplicate = r.accepted[rec.WebhookID]
	switch {
	case rec.Status == 429:
		r.stats.RateLimited++
	case rec.Status >= 200 && rec.Status < 300:
		r.stats.Accepted++
		if rec.Duplicate {
			r.stats.Duplicates++
		} else if rec.WebhookID != "" {
			r.accepted[rec.WebhookID] = struct{}{}
			r.stats.Effects++
		}
	default:
		r.stats.Rejected++
	}
	if rec.SignatureValid != nil && !*rec.SignatureValid {
		r.stats.InvalidSignatures++
	}
	if len(r.history) > 0 {
		r.history[r.next] = rec
		r.next = (r.next + 1) % len(r.history)
		if r.next == 0 {
			r.full = true
		}
	}
	s.appendLocked(name, rec)
	return rec
}

func (s *Simulator) Configure(name string, p ConfigPatch) (ReceiverView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.get(name)
	cfg, err := p.apply(r.cfg)
	if err != nil {
		return ReceiverView{}, err
	}
	r.cfg = cfg
	return ReceiverView{Name: name, Config: r.cfg, Stats: r.stats}, s.saveLocked()
}

func (s *Simulator) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.receivers, name)
	return s.saveLocked()
}

// Reset clears statistics, history, and the receipt log of every receiver
// but keeps configs.
func (s *Simulator) Reset() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.receivers {
		r.stats = Stats{}
		r.accepted = map[string]struct{}{}
		r.history = make([]Received, s.historySize)
		r.next, r.full = 0, false
	}
	return s.truncateLocked()
}

func (s *Simulator) List() []ReceiverView {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := slices.Sorted(maps.Keys(s.receivers))
	out := make([]ReceiverView, 0, len(names))
	for _, n := range names {
		r := s.receivers[n]
		out = append(out, ReceiverView{Name: n, Config: r.cfg, Stats: r.stats})
	}
	return out
}

// View returns a receiver with its most recent `limit` requests, newest first.
func (s *Simulator) View(name string, limit int) (ReceiverView, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.receivers[name]
	if !ok {
		return ReceiverView{}, false
	}
	n := r.next
	if r.full {
		n = len(r.history)
	}
	limit = min(limit, n)
	recent := make([]Received, 0, limit)
	for i := 1; i <= limit; i++ {
		recent = append(recent, r.history[(r.next-i+len(r.history))%len(r.history)])
	}
	return ReceiverView{Name: name, Config: r.cfg, Stats: r.stats, Received: recent}, true
}

// eventSummary extracts the identifying fields of a webhook payload.
func eventSummary(body []byte) (id, typ string) {
	var e struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	_ = json.Unmarshal(body, &e)
	return e.ID, e.Type
}
