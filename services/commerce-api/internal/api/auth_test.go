package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v5"
	"go.uber.org/zap"

	"github.com/lukalopusina/webhook-platform/platform/httpx"
)

func TestRequireOperator(t *testing.T) {
	const token = "operator-token-for-tests"
	for name, tc := range map[string]struct {
		auth   *Auth
		header string
		want   int
	}{
		"no token":               {NewAuth(token), "", http.StatusUnauthorized},
		"wrong token":            {NewAuth(token), "Bearer nope-nope-nope-nope", http.StatusForbidden},
		"merchant key":           {NewAuth(token), "Bearer mk_abc", http.StatusForbidden},
		"operator token":         {NewAuth(token), "Bearer " + token, http.StatusNoContent},
		"not a bearer token":     {NewAuth(token), "Basic " + token, http.StatusUnauthorized},
		"no operator configured": {NewAuth(""), "Bearer " + token, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			e := httpx.New(zap.NewNop())
			e.GET("/x", func(c *echo.Context) error { return c.NoContent(http.StatusNoContent) }, tc.auth.RequireOperator)
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}
			rec := httptest.NewRecorder()
			e.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestAPIKeys(t *testing.T) {
	key, hash, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(key, apiKeyPrefix) || len(key) < 40 {
		t.Fatalf("key %q: want the %s prefix and 256 random bits", key, apiKeyPrefix)
	}
	other, _, _ := NewAPIKey()
	switch {
	case !merchantKeyMatches(key, hash):
		t.Fatal("the merchant's own key does not match")
	case merchantKeyMatches(other, hash):
		t.Fatal("another merchant's key matches")
	case merchantKeyMatches(key, nil):
		t.Fatal("a key matches a merchant without a key")
	}
}
