package auth

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	issuer   = "https://team.cloudflareaccess.com"
	audience = "aud-tag"
)

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func jwks(t *testing.T, key *rsa.PublicKey) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func sign(t *testing.T, key *rsa.PrivateKey, method jwt.SigningMethod, c claims) string {
	t.Helper()
	tok := jwt.NewWithClaims(method, c)
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestCloudflare(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	srv := jwks(t, &key.PublicKey)
	cf, err := NewCloudflare(srv.URL, issuer, audience)
	if err != nil {
		t.Fatal(err)
	}

	good := claims{Email: "me@example.com"}
	good.Issuer, good.Audience, good.Subject = issuer, jwt.ClaimStrings{audience}, "sub"
	good.ExpiresAt = jwt.NewNumericDate(time.Now().Add(time.Hour))
	with := func(mod func(*claims)) claims { c := good; mod(&c); return c }

	tests := []struct {
		name   string
		token  string
		wantOK bool
	}{
		{"valid", sign(t, key, jwt.SigningMethodRS256, good), true},
		{"missing header", "", false},
		{"wrong audience", sign(t, key, jwt.SigningMethodRS256, with(func(c *claims) { c.Audience = jwt.ClaimStrings{"other"} })), false},
		{"wrong issuer", sign(t, key, jwt.SigningMethodRS256, with(func(c *claims) { c.Issuer = "https://evil.example" })), false},
		{"expired", sign(t, key, jwt.SigningMethodRS256, with(func(c *claims) { c.ExpiresAt = jwt.NewNumericDate(time.Now().Add(-time.Hour)) })), false},
		{"no expiry", sign(t, key, jwt.SigningMethodRS256, with(func(c *claims) { c.ExpiresAt = nil })), false},
		{"signed by another key", sign(t, other, jwt.SigningMethodRS256, good), false},
		{"garbage", "not.a.jwt", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			if tc.token != "" {
				r.Header.Set(cloudflareHeader, tc.token)
			}
			u, err := cf.Authenticate(r)
			if tc.wantOK && (err != nil || u.Email != "me@example.com") {
				t.Fatalf("want ok, got %+v %v", u, err)
			}
			if !tc.wantOK && err == nil {
				t.Fatalf("want rejection, got %+v", u)
			}
		})
	}

	t.Run("service token falls back to subject", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set(cloudflareHeader, sign(t, key, jwt.SigningMethodRS256, with(func(c *claims) { c.Email = "" })))
		u, err := cf.Authenticate(r)
		if err != nil || u.Email != "sub" {
			t.Fatalf("got %+v %v", u, err)
		}
	})
}

func TestMiddleware(t *testing.T) {
	var gotUser User
	h := Middleware(None{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUser, _ = FromContext(r.Context())
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	if gotUser.Email != "dev@localhost" {
		t.Fatalf("user not in context: %+v", gotUser)
	}

	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	cf, _ := NewCloudflare(jwks(t, &key.PublicKey).URL, issuer, audience)
	rec := httptest.NewRecorder()
	Middleware(cf)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("handler must not run without a token")
	})).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", rec.Code)
	}
}
