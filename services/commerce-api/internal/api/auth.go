package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"

	"github.com/labstack/echo/v5"

	"github.com/lukalopusina/webhook-platform/platform/httpx"
)

// Auth authenticates API requests by bearer token. A merchant's API key
// reaches only that merchant's routes; the operator token (dashboard, seed
// tool, load generator) reaches every route. Without an operator token, the
// cross-merchant routes are closed.
type Auth struct {
	operator []byte // SHA-256 of the operator token, nil if none is configured
}

func NewAuth(operatorToken string) *Auth {
	if operatorToken == "" {
		return &Auth{}
	}
	return &Auth{operator: HashAPIKey(operatorToken)}
}

const apiKeyPrefix = "mk_"

// NewAPIKey returns a new merchant API key and its hash; only the hash is stored.
func NewAPIKey() (key string, hash []byte, err error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	key = apiKeyPrefix + base64.RawURLEncoding.EncodeToString(b)
	return key, HashAPIKey(key), nil
}

// HashAPIKey is SHA-256: the keys are 256 random bits, so a slow password
// hash would add nothing.
func HashAPIKey(key string) []byte {
	h := sha256.Sum256([]byte(key))
	return h[:]
}

func bearer(c *echo.Context) string {
	h := c.Request().Header.Get(echo.HeaderAuthorization)
	if tok, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(tok)
	}
	return ""
}

func (a *Auth) isOperator(token string) bool {
	return a.operator != nil && subtle.ConstantTimeCompare(HashAPIKey(token), a.operator) == 1
}

func unauthenticated(c *echo.Context) error {
	c.Response().Header().Set("WWW-Authenticate", `Bearer realm="webhook-platform"`)
	return httpx.NewError(http.StatusUnauthorized, "unauthenticated", "missing bearer token")
}

func forbidden() error {
	return httpx.NewError(http.StatusForbidden, "forbidden", "the token does not grant access to this resource")
}

// RequireOperator guards the routes that span merchants.
func (a *Auth) RequireOperator(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c *echo.Context) error {
		tok := bearer(c)
		if tok == "" {
			return unauthenticated(c)
		}
		if !a.isOperator(tok) {
			return forbidden()
		}
		return next(c)
	}
}

// merchantKeyMatches reports whether token is the merchant's API key.
func merchantKeyMatches(token string, keyHash []byte) bool {
	return keyHash != nil && subtle.ConstantTimeCompare(HashAPIKey(token), keyHash) == 1
}
