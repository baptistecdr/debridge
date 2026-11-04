// Package auth authenticates API requests.
//
// In production Debridge sits behind Cloudflare Access, which handles the
// login (SSO, one-time PIN, …) and forwards each request with a signed JWT in
// the Cf-Access-Jwt-Assertion header. Debridge verifies that JWT itself, so a
// request that reaches the server without going through Access is rejected.
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/MicahParks/keyfunc/v3"
	"github.com/golang-jwt/jwt/v5"
)

const cloudflareHeader = "Cf-Access-Jwt-Assertion"

type User struct {
	Email string
}

type Authenticator interface {
	Authenticate(r *http.Request) (User, error)
}

type ctxKey struct{}

func FromContext(ctx context.Context) (User, bool) {
	u, ok := ctx.Value(ctxKey{}).(User)
	return u, ok
}

// Middleware rejects unauthenticated requests with 401 and stores the user
// in the request context.
func Middleware(a Authenticator) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u, err := a.Authenticate(r)
			if err != nil {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, u)))
		})
	}
}

// None accepts every request. For local development only.
type None struct{}

func (None) Authenticate(*http.Request) (User, error) { return User{Email: "dev@localhost"}, nil }

// Cloudflare validates Cloudflare Access JWTs.
type Cloudflare struct {
	keys     keyfunc.Keyfunc
	issuer   string
	audience string
}

// NewCloudflare fetches the team's signing keys from jwksURL (normally
// https://<team>.cloudflareaccess.com/cdn-cgi/access/certs) and keeps them
// refreshed. issuer is https://<team>.cloudflareaccess.com; audience is the
// Access application's AUD tag.
func NewCloudflare(jwksURL, issuer, audience string) (*Cloudflare, error) {
	k, err := keyfunc.NewDefault([]string{jwksURL})
	if err != nil {
		return nil, fmt.Errorf("load Cloudflare Access keys: %w", err)
	}
	return &Cloudflare{keys: k, issuer: issuer, audience: audience}, nil
}

type claims struct {
	jwt.RegisteredClaims
	Email string `json:"email"`
}

func (c *Cloudflare) Authenticate(r *http.Request) (User, error) {
	raw := r.Header.Get(cloudflareHeader)
	if raw == "" {
		return User{}, errors.New("missing " + cloudflareHeader)
	}
	var cl claims
	_, err := jwt.ParseWithClaims(raw, &cl, c.keys.Keyfunc,
		jwt.WithValidMethods([]string{"RS256"}),
		jwt.WithIssuer(c.issuer),
		jwt.WithAudience(c.audience),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return User{}, err
	}
	email := cl.Email
	if email == "" {
		// Service tokens carry no email; fall back to the subject.
		email = cl.Subject
	}
	if strings.TrimSpace(email) == "" {
		return User{}, errors.New("token has no identity")
	}
	return User{Email: email}, nil
}
