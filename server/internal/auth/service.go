package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/Fenron-dev/Quest-Log/server/internal/store"
)

const (
	// AccessTTL is how long an access token is valid.
	AccessTTL = 15 * time.Minute
	// RefreshTTL is how long a refresh token is valid; every refresh starts
	// it again, so a device in use stays signed in.
	RefreshTTL = 60 * 24 * time.Hour

	// Prefixes make the tokens recognisable, e.g. for secret scanners.
	accessPrefix  = "qla_"
	refreshPrefix = "qlr_"
	tokenBytes    = 32
)

var (
	// ErrInvalidCredentials means the username or password is wrong.
	ErrInvalidCredentials = errors.New("auth: invalid credentials")
	// ErrInvalidToken means a token is unknown, expired or revoked.
	ErrInvalidToken = errors.New("auth: invalid or expired token")
)

// Store is the part of the database the service needs.
type Store interface {
	UserByUsername(ctx context.Context, username string) (store.User, error)
	CreateSession(ctx context.Context, s store.NewSession) error
	SessionByAccess(ctx context.Context, accessHash []byte, now time.Time) (store.SessionInfo, error)
	Rotate(ctx context.Context, r store.Rotation) (store.SessionInfo, error)
	RevokeSession(ctx context.Context, sessionID string, now time.Time) error
	Audit(ctx context.Context, userID, action string, success bool) error
}

// Tokens is a fresh token pair.
type Tokens struct {
	AccessToken  string
	AccessTTL    time.Duration
	RefreshToken string
	RefreshTTL   time.Duration
}

// Identity is the signed-in user behind a request.
type Identity struct {
	UserID    string
	Username  string
	SessionID string
}

// Service signs users in and checks tokens.
type Service struct {
	store Store
	log   *slog.Logger
	now   func() time.Time
}

// NewService returns a service using st. now may be nil (time.Now).
func NewService(st Store, log *slog.Logger, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{store: st, log: log, now: now}
}

// Login checks the password and opens a session for device.
func (s *Service) Login(ctx context.Context, username, password, device string) (Tokens, error) {
	u, err := s.store.UserByUsername(ctx, username)
	if errors.Is(err, store.ErrNotFound) {
		equalizeTiming(password)
		s.audit(ctx, "", "login", false)
		return Tokens{}, ErrInvalidCredentials
	}
	if err != nil {
		return Tokens{}, err
	}
	if !CheckPassword(u.PasswordHash, password) || u.Disabled {
		s.audit(ctx, u.ID, "login", false)
		return Tokens{}, ErrInvalidCredentials
	}

	now := s.now()
	access, accessHash, err := newToken(accessPrefix)
	if err != nil {
		return Tokens{}, err
	}
	refresh, refreshHash, err := newToken(refreshPrefix)
	if err != nil {
		return Tokens{}, err
	}
	if err := s.store.CreateSession(ctx, store.NewSession{
		ID:             store.NewID(),
		UserID:         u.ID,
		Device:         device,
		AccessHash:     accessHash,
		AccessExpires:  now.Add(AccessTTL),
		RefreshHash:    refreshHash,
		RefreshExpires: now.Add(RefreshTTL),
		Now:            now,
	}); err != nil {
		return Tokens{}, err
	}
	s.audit(ctx, u.ID, "login", true)
	return Tokens{AccessToken: access, AccessTTL: AccessTTL, RefreshToken: refresh, RefreshTTL: RefreshTTL}, nil
}

// Refresh exchanges a refresh token for a new pair. The old refresh token
// stops working; presenting it again ends the session.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	if !wellFormed(refreshToken, refreshPrefix) {
		return Tokens{}, ErrInvalidToken
	}
	now := s.now()
	access, accessHash, err := newToken(accessPrefix)
	if err != nil {
		return Tokens{}, err
	}
	refresh, refreshHash, err := newToken(refreshPrefix)
	if err != nil {
		return Tokens{}, err
	}
	info, err := s.store.Rotate(ctx, store.Rotation{
		OldRefreshHash: hashToken(refreshToken),
		AccessHash:     accessHash,
		AccessExpires:  now.Add(AccessTTL),
		RefreshHash:    refreshHash,
		RefreshExpires: now.Add(RefreshTTL),
		Now:            now,
	})
	switch {
	case errors.Is(err, store.ErrTokenReused):
		s.log.Warn("refresh token used twice; session revoked")
		s.audit(ctx, info.UserID, "refresh_reused", false)
		return Tokens{}, ErrInvalidToken
	case errors.Is(err, store.ErrNotFound):
		return Tokens{}, ErrInvalidToken
	case err != nil:
		return Tokens{}, err
	}
	return Tokens{AccessToken: access, AccessTTL: AccessTTL, RefreshToken: refresh, RefreshTTL: RefreshTTL}, nil
}

// Authenticate returns the identity behind an access token.
func (s *Service) Authenticate(ctx context.Context, accessToken string) (Identity, error) {
	if !wellFormed(accessToken, accessPrefix) {
		return Identity{}, ErrInvalidToken
	}
	info, err := s.store.SessionByAccess(ctx, hashToken(accessToken), s.now())
	if errors.Is(err, store.ErrNotFound) {
		return Identity{}, ErrInvalidToken
	}
	if err != nil {
		return Identity{}, err
	}
	return Identity{UserID: info.UserID, Username: info.Username, SessionID: info.SessionID}, nil
}

// Logout ends the session of id.
func (s *Service) Logout(ctx context.Context, id Identity) error {
	if err := s.store.RevokeSession(ctx, id.SessionID, s.now()); err != nil {
		return err
	}
	s.audit(ctx, id.UserID, "logout", true)
	return nil
}

// audit records an event; a failure is logged but does not fail the request.
func (s *Service) audit(ctx context.Context, userID, action string, ok bool) {
	if err := s.store.Audit(ctx, userID, action, ok); err != nil {
		s.log.Error("audit log write failed", "action", action, "err", err)
	}
}

func newToken(prefix string) (string, []byte, error) {
	b := make([]byte, tokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", nil, err
	}
	tok := prefix + base64.RawURLEncoding.EncodeToString(b)
	return tok, hashToken(tok), nil
}

// hashToken is what the database keeps instead of the token. The tokens are
// random and long, so a fast hash is enough.
func hashToken(tok string) []byte {
	sum := sha256.Sum256([]byte(tok))
	return sum[:]
}

func wellFormed(tok, prefix string) bool {
	rest, ok := strings.CutPrefix(tok, prefix)
	if !ok {
		return false
	}
	b, err := base64.RawURLEncoding.DecodeString(rest)
	return err == nil && len(b) == tokenBytes
}
