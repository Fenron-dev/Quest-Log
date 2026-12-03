// Package httpapi is the server's REST API for the Quest-Log app.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"
	"unicode"

	"github.com/Fenron-dev/Quest-Log/server/internal/auth"
)

// Authenticator signs users in and checks tokens (auth.Service).
type Authenticator interface {
	Login(ctx context.Context, username, password, device string) (auth.Tokens, error)
	Refresh(ctx context.Context, refreshToken string) (auth.Tokens, error)
	Authenticate(ctx context.Context, accessToken string) (auth.Identity, error)
	Logout(ctx context.Context, id auth.Identity) error
}

// Options configures the API.
type Options struct {
	Auth Authenticator
	// ITFlow is nil when no ITFlow connection is configured.
	ITFlow ITFlow
	Logger *slog.Logger
	// TrustedProxies are proxies whose X-Forwarded-For header is believed.
	TrustedProxies []netip.Prefix
	// HSTS adds Strict-Transport-Security; true whenever clients reach the
	// server over HTTPS.
	HSTS bool
	// Now replaces time.Now in tests.
	Now func() time.Time
}

type server struct {
	auth    Authenticator
	itflow  ITFlow
	log     *slog.Logger
	proxies []netip.Prefix
	hsts    bool

	apiLimit   *limiter // every request, per client address
	loginLimit *limiter // sign-in attempts, per client address
	userLimit  *limiter // failed sign-ins, per username
}

// New returns the API handler.
func New(o Options) http.Handler {
	now := o.Now
	if now == nil {
		now = time.Now
	}
	s := &server{
		auth:       o.Auth,
		itflow:     o.ITFlow,
		log:        o.Logger,
		proxies:    o.TrustedProxies,
		hsts:       o.HSTS,
		apiLimit:   newLimiter(20, 120, now),
		loginLimit: newLimiter(1.0/30, 10, now),
		userLimit:  newLimiter(1.0/60, 10, now),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/auth/login", s.login)
	mux.HandleFunc("POST /api/v1/auth/refresh", s.refresh)
	mux.Handle("POST /api/v1/auth/logout", s.requireAuth(s.logout))
	mux.Handle("GET /api/v1/me", s.requireAuth(s.me))
	s.routeITFlow(mux)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found")
	})

	return s.recoverer(s.headers(s.logRequests(s.rateLimit(mux))))
}

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	TokenType        string `json:"token_type"`
	ExpiresIn        int64  `json:"expires_in"`
	RefreshToken     string `json:"refresh_token"`
	RefreshExpiresIn int64  `json:"refresh_expires_in"`
}

func newTokenResponse(t auth.Tokens) tokenResponse {
	return tokenResponse{
		AccessToken:      t.AccessToken,
		TokenType:        "Bearer",
		ExpiresIn:        int64(t.AccessTTL.Seconds()),
		RefreshToken:     t.RefreshToken,
		RefreshExpiresIn: int64(t.RefreshTTL.Seconds()),
	}
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
	Device   string `json:"device"`
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if !s.loginLimit.Allow(s.clientKey(r)) {
		tooManyRequests(w)
		return
	}
	var req loginRequest
	if !decode(w, r, &req) {
		return
	}
	username := strings.TrimSpace(req.Username)
	if username == "" || len(username) > 200 || req.Password == "" || len(req.Password) > 1024 {
		writeError(w, http.StatusBadRequest, "bad_request")
		return
	}
	userKey := strings.ToLower(username)
	if !s.userLimit.Ok(userKey) {
		tooManyRequests(w)
		return
	}
	tokens, err := s.auth.Login(r.Context(), username, req.Password, deviceLabel(req.Device))
	if errors.Is(err, auth.ErrInvalidCredentials) {
		s.userLimit.Take(userKey)
		writeError(w, http.StatusUnauthorized, "invalid_credentials")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newTokenResponse(tokens))
}

type refreshRequest struct {
	RefreshToken string `json:"refresh_token"`
}

func (s *server) refresh(w http.ResponseWriter, r *http.Request) {
	var req refreshRequest
	if !decode(w, r, &req) {
		return
	}
	tokens, err := s.auth.Refresh(r.Context(), req.RefreshToken)
	if errors.Is(err, auth.ErrInvalidToken) {
		writeError(w, http.StatusUnauthorized, "invalid_token")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newTokenResponse(tokens))
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if err := s.auth.Logout(r.Context(), identity(r)); err != nil {
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type meResponse struct {
	Username string `json:"username"`
}

func (s *server) me(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, meResponse{Username: identity(r).Username})
}

// deviceLabel keeps the app's device name short and printable.
func deviceLabel(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, strings.TrimSpace(s))
	if r := []rune(s); len(r) > 64 {
		s = string(r[:64])
	}
	if s == "" {
		return "unbekannt"
	}
	return s
}
