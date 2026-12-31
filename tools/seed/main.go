// Command seed creates the experiment data set: SEED_MERCHANTS merchants, each
// with SEED_ENDPOINTS endpoints pointing at merchant-simulator receivers. The
// first four are the demo merchants, each with a different behaviour profile;
// further merchants are healthy. Merchants that already exist (by name) are
// skipped, so running it twice is safe. It prints each new merchant's API key,
// which the API shows only once.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/lukalopusina/webhook-platform/platform/env"
	"github.com/lukalopusina/webhook-platform/platform/event"
)

type merchant struct {
	name     string
	receiver string
	profile  string
}

var demo = []merchant{
	{"Acme Outdoor", "acme-outdoor", "healthy"},
	{"Legacy Furniture", "legacy-furniture", "slow"},
	{"Flaky Gadgets", "flaky-gadgets", "unstable"},
	{"Offline Books", "offline-books", "down"},
}

// dataSet returns n merchants: the demo set, then healthy "Merchant NN".
func dataSet(n int) []merchant {
	if n <= len(demo) {
		return demo[:n]
	}
	out := append([]merchant{}, demo...)
	for i := len(demo) + 1; i <= n; i++ {
		out = append(out, merchant{fmt.Sprintf("Merchant %02d", i), fmt.Sprintf("merchant-%02d", i), "healthy"})
	}
	return out
}

// receiverName is the simulator receiver of the merchant's i-th endpoint (from 1).
func receiverName(m merchant, i int) string {
	if i == 1 {
		return m.receiver
	}
	return fmt.Sprintf("%s-%d", m.receiver, i)
}

type client struct {
	token string
}

func main() {
	var l env.Loader
	apiURL := l.String("API_URL", "http://localhost:18080")
	apiToken := l.String("API_TOKEN", "")
	simURL := l.String("SIMULATOR_URL", "http://localhost:18090")
	// Base URL of the simulator as seen by the commerce API (inside Compose: the service name).
	targetURL := l.String("WEBHOOK_TARGET_URL", "http://merchant-simulator:8090")
	merchants := l.Int("SEED_MERCHANTS", len(demo))
	endpoints := l.Int("SEED_ENDPOINTS", 1)
	l.Check(apiToken != "", "API_TOKEN (the API's operator token) is required")
	l.Check(merchants > 0 && merchants <= 1000, "SEED_MERCHANTS must be in 1..1000")
	l.Check(endpoints > 0 && endpoints <= 20, "SEED_ENDPOINTS must be in 1..20")
	err := l.Err()
	if err == nil {
		err = client{token: apiToken}.run(context.Background(), apiURL, simURL, targetURL, dataSet(merchants), endpoints)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "seed:", err)
		os.Exit(1)
	}
}

func (c client) run(ctx context.Context, apiURL, simURL, targetURL string, set []merchant, endpoints int) error {
	var existing struct {
		Data []struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := c.call(ctx, http.MethodGet, apiURL+"/v1/merchants", nil, &existing); err != nil {
		return err
	}
	have := map[string]bool{}
	for _, m := range existing.Data {
		have[m.Name] = true
	}

	for _, d := range set {
		if have[d.name] {
			fmt.Printf("skip    %-18s already exists\n", d.name)
			continue
		}
		var m struct {
			ID     string `json:"id"`
			APIKey string `json:"api_key"`
		}
		if err := c.call(ctx, http.MethodPost, apiURL+"/v1/merchants", map[string]any{"name": d.name}, &m); err != nil {
			return err
		}
		for i := 1; i <= endpoints; i++ {
			receiver := receiverName(d, i)
			var ep struct {
				Secret string `json:"secret"`
			}
			if err := c.call(ctx, http.MethodPost, apiURL+"/v1/merchants/"+m.ID+"/endpoints", map[string]any{
				"url":         targetURL + "/hooks/" + receiver,
				"description": d.profile + " receiver (simulator)",
				"event_types": event.Types,
			}, &ep); err != nil {
				return err
			}
			if err := c.call(ctx, http.MethodPut, simURL+"/control/receivers/"+receiver,
				map[string]any{"profile": d.profile, "secret": ep.Secret}, nil); err != nil {
				return err
			}
		}
		fmt.Printf("created %-18s %s -> %s x%d (%s), api key %s\n", d.name, m.ID, d.receiver, endpoints, d.profile, m.APIKey)
	}
	return nil
}

func (c client) call(ctx context.Context, method, url string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("%s %s: %s: %s", method, url, resp.Status, msg)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
