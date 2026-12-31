package webhook

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"93.184.215.14":          true,
		"2606:4700::1111":        true,
		"127.0.0.1":              false,
		"::1":                    false,
		"10.1.2.3":               false,
		"172.16.0.1":             false,
		"192.168.1.1":            false,
		"169.254.169.254":        false, // cloud metadata service
		"100.64.0.1":             false,
		"0.0.0.0":                false,
		"255.255.255.255":        false,
		"224.0.0.1":              false,
		"fd00::1":                false,
		"fe80::1":                false,
		"::ffff:127.0.0.1":       false, // IPv4-mapped loopback
		"::ffff:169.254.169.254": false,
		"64:ff9b::a9fe:a9fe":     false, // NAT64 form of 169.254.169.254
		"2002:7f00:1::1":         false, // 6to4 form of 127.0.0.1
	} {
		if got := PublicAddr(netip.MustParseAddr(addr)); got != want {
			t.Errorf("PublicAddr(%s) = %v, want %v", addr, got, want)
		}
	}
}

func TestCheckURL(t *testing.T) {
	g := NewGuard("merchant-simulator, Allowed.Internal")
	ctx := context.Background()
	for raw, wantErr := range map[string]bool{
		"https://93.184.215.14/hooks":             false,
		"http://merchant-simulator:8090/hooks/a":  false, // allowlisted, not resolved
		"http://allowed.internal/hooks":           false, // case-insensitive
		"http://127.0.0.1:8080/v1/merchants":      true,
		"http://[::1]/":                           true,
		"http://169.254.169.254/latest/meta-data": true,
		"http://localhost:5432/":                  true, // resolves to loopback
		"http://[::ffff:10.0.0.1]/":               true,
		"ftp://93.184.215.14/":                    true,
		"/relative":                               true,
		"https://user:pass@93.184.215.14/":        true,
	} {
		_, err := g.CheckURL(ctx, raw)
		if (err != nil) != wantErr {
			t.Errorf("CheckURL(%q) error = %v, want error %v", raw, err, wantErr)
		}
	}
}

func TestSenderRefusesPrivateAddressAtConnect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	ep := Endpoint{URL: srv.URL + "/hook", Secret: "whsec_c2VjcmV0c2VjcmV0c2VjcmV0"}

	// A URL that passed registration (or was stored before the guard) but now
	// points at a private address, as after a DNS change.
	a := NewSender(2*time.Second, false, NewGuard("")).Send(context.Background(), ep, "msg_1", []byte(`{}`), 1)
	if a.Succeeded() || !strings.Contains(a.Error, ErrForbiddenDestination.Error()) {
		t.Fatalf("attempt to a loopback address: %+v, want a refused connection", a)
	}

	host := mustHost(t, srv.URL)
	a = NewSender(2*time.Second, false, NewGuard(host)).Send(context.Background(), ep, "msg_2", []byte(`{}`), 1)
	if !a.Succeeded() {
		t.Fatalf("attempt to an allowlisted host: %+v, want success", a)
	}
}

func TestDialRefusalIsWrapped(t *testing.T) {
	_, err := NewGuard("").CheckURL(context.Background(), "http://10.0.0.1/")
	if !errors.Is(err, ErrForbiddenDestination) {
		t.Fatalf("CheckURL error = %v, want ErrForbiddenDestination", err)
	}
}

func mustHost(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Hostname()
}
