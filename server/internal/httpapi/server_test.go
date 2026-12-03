package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Fenron-dev/Quest-Log/server/internal/auth"
)

// fakeAuth accepts one user and hands out predictable tokens.
type fakeAuth struct {
	mu       sync.Mutex
	logins   int
	loggedIn map[string]bool // access token -> valid
	fail     error           // returned by Authenticate when set
	devices  []string
}

func newFakeAuth() *fakeAuth { return &fakeAuth{loggedIn: map[string]bool{}} }

func (f *fakeAuth) Login(_ context.Context, user, pw, device string) (auth.Tokens, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.devices = append(f.devices, device)
	if !strings.EqualFold(user, "techniker") || pw != "richtig" {
		return auth.Tokens{}, auth.ErrInvalidCredentials
	}
	f.logins++
	tok := "qla_access" + string(rune('0'+f.logins))
	f.loggedIn[tok] = true
	return auth.Tokens{AccessToken: tok, AccessTTL: auth.AccessTTL, RefreshToken: "qlr_refresh", RefreshTTL: auth.RefreshTTL}, nil
}

func (f *fakeAuth) Refresh(_ context.Context, rt string) (auth.Tokens, error) {
	if rt != "qlr_refresh" {
		return auth.Tokens{}, auth.ErrInvalidToken
	}
	return auth.Tokens{AccessToken: "qla_new", AccessTTL: auth.AccessTTL, RefreshToken: "qlr_next", RefreshTTL: auth.RefreshTTL}, nil
}

func (f *fakeAuth) Authenticate(_ context.Context, tok string) (auth.Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return auth.Identity{}, f.fail
	}
	if !f.loggedIn[tok] {
		return auth.Identity{}, auth.ErrInvalidToken
	}
	return auth.Identity{UserID: "u1", Username: "Techniker", SessionID: tok}, nil
}

func (f *fakeAuth) Logout(_ context.Context, id auth.Identity) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.loggedIn, id.SessionID)
	return nil
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type harness struct {
	h     http.Handler
	auth  *fakeAuth
	clock *testClock
	logs  *bytes.Buffer
}

func newHarness(t *testing.T, proxies ...netip.Prefix) *harness {
	t.Helper()
	logs := &bytes.Buffer{}
	fa := newFakeAuth()
	c := &testClock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	h := New(Options{
		Auth:           fa,
		Logger:         slog.New(slog.NewJSONHandler(logs, nil)),
		TrustedProxies: proxies,
		HSTS:           true,
		Now:            c.now,
	})
	return &harness{h: h, auth: fa, clock: c, logs: logs}
}

func (h *harness) do(method, path, body string, header ...string) *httptest.ResponseRecorder {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rd)
	req.RemoteAddr = "192.0.2.10:40000"
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.h.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e apiError
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("error body %q: %v", rec.Body.String(), err)
	}
	return e.Code
}

func TestLoginFlow(t *testing.T) {
	h := newHarness(t)
	rec := h.do("POST", "/api/v1/auth/login", `{"username":"Techniker","password":"richtig","device":"Pixel\u0007 8"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	var tok tokenResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil {
		t.Fatal(err)
	}
	if tok.TokenType != "Bearer" || tok.ExpiresIn != 900 || tok.RefreshToken != "qlr_refresh" || tok.RefreshExpiresIn != 60*24*3600 {
		t.Fatalf("token response %+v", tok)
	}
	if h.auth.devices[0] != "Pixel 8" {
		t.Fatalf("device label not cleaned: %q", h.auth.devices[0])
	}

	rec = h.do("GET", "/api/v1/me", "", "Authorization", "Bearer "+tok.AccessToken)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"username":"Techniker"`) {
		t.Fatalf("me: %d %s", rec.Code, rec.Body)
	}

	rec = h.do("POST", "/api/v1/auth/refresh", `{"refresh_token":"qlr_refresh"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "qlr_next") {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body)
	}
	rec = h.do("POST", "/api/v1/auth/refresh", `{"refresh_token":"qlr_stolen"}`)
	if rec.Code != http.StatusUnauthorized || errorCode(t, rec) != "invalid_token" {
		t.Fatalf("bad refresh: %d %s", rec.Code, rec.Body)
	}

	rec = h.do("POST", "/api/v1/auth/logout", "", "Authorization", "Bearer "+tok.AccessToken)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rec.Code)
	}
	rec = h.do("GET", "/api/v1/me", "", "Authorization", "Bearer "+tok.AccessToken)
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatalf("after logout: %d", rec.Code)
	}
}

func TestLoginRejects(t *testing.T) {
	h := newHarness(t)
	cases := []struct {
		body string
		code int
		err  string
	}{
		{`{"username":"techniker","password":"falsch"}`, 401, "invalid_credentials"},
		{`{"username":"","password":"x"}`, 400, "bad_request"},
		{`{"username":"techniker"}`, 400, "bad_request"},
		{`{"username":"techniker","password":"x","admin":true}`, 400, "bad_request"},
		{`{"username":"techniker","password":"x"} {}`, 400, "bad_request"},
		{`not json`, 400, "bad_request"},
		{`{"username":"techniker","password":"` + strings.Repeat("x", maxBodyBytes) + `"}`, 413, "body_too_large"},
	}
	for _, tc := range cases {
		rec := h.do("POST", "/api/v1/auth/login", tc.body)
		if rec.Code != tc.code || errorCode(t, rec) != tc.err {
			t.Errorf("%.60s: %d %s", tc.body, rec.Code, rec.Body)
		}
	}
}

func TestAuthRequired(t *testing.T) {
	h := newHarness(t)
	for _, hdr := range []string{"", "Basic abc", "Bearer ", "Bearer qla_unknown"} {
		rec := h.do("GET", "/api/v1/me", "", "Authorization", hdr)
		if rec.Code != http.StatusUnauthorized || errorCode(t, rec) != "unauthorized" {
			t.Errorf("%q: %d", hdr, rec.Code)
		}
	}
	h.auth.fail = errors.New("database down: secret detail")
	rec := h.do("GET", "/api/v1/me", "", "Authorization", "Bearer qla_x")
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret detail") {
		t.Fatalf("internal error leaked: %d %s", rec.Code, rec.Body)
	}
}

func TestHeadersAndNotFound(t *testing.T) {
	h := newHarness(t)
	rec := h.do("GET", "/nothing/here", "")
	if rec.Code != 404 || errorCode(t, rec) != "not_found" {
		t.Fatalf("404: %d %s", rec.Code, rec.Body)
	}
	for k, want := range map[string]string{
		"Cache-Control":             "no-store",
		"X-Content-Type-Options":    "nosniff",
		"Strict-Transport-Security": "max-age=31536000",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q", k, got)
		}
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("CORS header set")
	}
}

func TestLogsHoldNoSecrets(t *testing.T) {
	h := newHarness(t)
	h.do("POST", "/api/v1/auth/login", `{"username":"techniker","password":"richtig"}`)
	h.do("GET", "/api/v1/me?x=geheim", "", "Authorization", "Bearer qla_access1")
	logs := h.logs.String()
	for _, secret := range []string{"richtig", "qla_access1", "geheim", "192.0.2.10", "techniker"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log contains %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, `"route":"GET /api/v1/me"`) {
		t.Errorf("route missing from logs:\n%s", logs)
	}
}

func TestLoginRateLimit(t *testing.T) {
	h := newHarness(t)
	wrong := `{"username":"techniker","password":"falsch"}`
	for i := range 10 {
		if rec := h.do("POST", "/api/v1/auth/login", wrong); rec.Code != 401 {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	if rec := h.do("POST", "/api/v1/auth/login", wrong); rec.Code != 429 || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("11th attempt: %d", rec.Code)
	}
	// Even the right password waits until the limit refills.
	right := `{"username":"techniker","password":"richtig"}`
	if rec := h.do("POST", "/api/v1/auth/login", right); rec.Code != 429 {
		t.Fatalf("right password during lockout: %d", rec.Code)
	}
	h.clock.advance(2 * time.Minute)
	if rec := h.do("POST", "/api/v1/auth/login", right); rec.Code != 200 {
		t.Fatalf("after waiting: %d %s", rec.Code, rec.Body)
	}
}

func TestClientKeyBehindProxy(t *testing.T) {
	proxy := netip.MustParsePrefix("10.0.0.0/8")
	s := &server{proxies: []netip.Prefix{proxy}}
	cases := []struct {
		remote, xff, want string
	}{
		{"10.0.0.2:5000", "198.51.100.7", "198.51.100.7"},
		{"10.0.0.2:5000", "203.0.113.9, 198.51.100.7, 10.0.0.3", "198.51.100.7"},
		{"10.0.0.2:5000", "", "10.0.0.2"},
		{"10.0.0.2:5000", "garbage", "10.0.0.2"},
		{"198.51.100.1:5000", "203.0.113.9", "198.51.100.1"}, // untrusted peer: header ignored
		{"[2001:db8:1:2:3:4:5:6]:443", "", "2001:db8:1:2::/64"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest("GET", "/", nil)
		req.RemoteAddr = tc.remote
		if tc.xff != "" {
			req.Header.Set("X-Forwarded-For", tc.xff)
		}
		if got := s.clientKey(req); got != tc.want {
			t.Errorf("%s / %q: got %s, want %s", tc.remote, tc.xff, got, tc.want)
		}
	}
}

func TestLimiter(t *testing.T) {
	c := &testClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	l := newLimiter(1, 2, c.now)
	if !l.Allow("a") || !l.Allow("a") || l.Allow("a") {
		t.Fatal("burst not enforced")
	}
	if !l.Allow("b") {
		t.Fatal("keys not separate")
	}
	c.advance(time.Second)
	if !l.Allow("a") || l.Allow("a") {
		t.Fatal("refill wrong")
	}
	if !l.Ok("c") {
		t.Fatal("Ok on fresh key")
	}
	l.Take("c")
	l.Take("c")
	if l.Ok("c") {
		t.Fatal("Take did not spend")
	}
	c.advance(time.Hour)
	l.Allow("d") // triggers a sweep
	if len(l.buckets) != 1 {
		t.Fatalf("idle buckets kept: %d", len(l.buckets))
	}
	l.maxKeys = 1
	if l.Allow("e") {
		t.Fatal("key cap not enforced")
	}
}
