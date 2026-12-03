package auth

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Fenron-dev/Quest-Log/server/internal/store"
)

// memStore mimics the PostgreSQL store, including refresh token reuse.
type memStore struct {
	mu       sync.Mutex
	users    map[string]store.User // by lower-case name
	sessions map[string]*memSession
	audits   []string
}

type memSession struct {
	id, userID                    string
	access, refresh, prevRefresh  []byte
	accessExpires, refreshExpires time.Time
	revoked                       bool
}

func newMemStore(t *testing.T, users ...store.User) *memStore {
	t.Helper()
	m := &memStore{users: map[string]store.User{}, sessions: map[string]*memSession{}}
	for _, u := range users {
		m.users[strings.ToLower(u.Username)] = u
	}
	return m
}

func (m *memStore) UserByUsername(_ context.Context, name string) (store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[strings.ToLower(name)]
	if !ok {
		return store.User{}, store.ErrNotFound
	}
	return u, nil
}

func (m *memStore) CreateSession(_ context.Context, s store.NewSession) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessions[s.ID] = &memSession{id: s.ID, userID: s.UserID, access: s.AccessHash, refresh: s.RefreshHash,
		accessExpires: s.AccessExpires, refreshExpires: s.RefreshExpires}
	return nil
}

func (m *memStore) username(id string) string {
	for _, u := range m.users {
		if u.ID == id {
			return u.Username
		}
	}
	return ""
}

func (m *memStore) SessionByAccess(_ context.Context, h []byte, now time.Time) (store.SessionInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if bytes.Equal(s.access, h) && !s.revoked && s.accessExpires.After(now) {
			return store.SessionInfo{SessionID: s.id, UserID: s.userID, Username: m.username(s.userID)}, nil
		}
	}
	return store.SessionInfo{}, store.ErrNotFound
}

func (m *memStore) Rotate(_ context.Context, r store.Rotation) (store.SessionInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.sessions {
		if bytes.Equal(s.refresh, r.OldRefreshHash) && !s.revoked && s.refreshExpires.After(r.Now) {
			s.prevRefresh, s.access, s.refresh = s.refresh, r.AccessHash, r.RefreshHash
			s.accessExpires, s.refreshExpires = r.AccessExpires, r.RefreshExpires
			return store.SessionInfo{SessionID: s.id, UserID: s.userID, Username: m.username(s.userID)}, nil
		}
	}
	for _, s := range m.sessions {
		if bytes.Equal(s.prevRefresh, r.OldRefreshHash) && !s.revoked {
			s.revoked = true
			return store.SessionInfo{UserID: s.userID}, store.ErrTokenReused
		}
	}
	return store.SessionInfo{}, store.ErrNotFound
}

func (m *memStore) RevokeSession(_ context.Context, id string, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sessions[id]; ok {
		s.revoked = true
	}
	return nil
}

func (m *memStore) Audit(_ context.Context, userID, action string, ok bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := "fail"
	if ok {
		result = "ok"
	}
	m.audits = append(m.audits, action+":"+result)
	return nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func setup(t *testing.T) (*Service, *memStore, *clock) {
	t.Helper()
	hash, err := HashPasswordWithIterations("richtiges-passwort", minIterations)
	if err != nil {
		t.Fatal(err)
	}
	st := newMemStore(t,
		store.User{ID: "u1", Username: "Techniker", PasswordHash: hash},
		store.User{ID: "u2", Username: "gesperrt", PasswordHash: hash, Disabled: true},
	)
	c := &clock{t: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	return NewService(st, quietLog(), c.now), st, c
}

func TestPasswordHashing(t *testing.T) {
	h, err := HashPasswordWithIterations("geheim", minIterations)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "pbkdf2-sha256$1000$") || strings.Contains(h, "geheim") {
		t.Fatalf("unexpected hash %q", h)
	}
	if !CheckPassword(h, "geheim") || CheckPassword(h, "Geheim") {
		t.Fatal("password check wrong")
	}
	h2, _ := HashPasswordWithIterations("geheim", minIterations)
	if h == h2 {
		t.Fatal("salt not random")
	}
	for _, bad := range []string{"", "plain", "pbkdf2-sha256$1$AAAA$AAAA", "md5$1000$x$y"} {
		if CheckPassword(bad, "geheim") {
			t.Fatalf("accepted malformed hash %q", bad)
		}
	}
	if _, err := HashPasswordWithIterations("x", 10); err == nil {
		t.Fatal("too few iterations accepted")
	}
}

func TestGeneratePassword(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		p, err := GeneratePassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != 23 || strings.Count(p, "-") != 3 || strings.ContainsAny(p, "ilo01") {
			t.Fatalf("bad password %q", p)
		}
		if seen[p] {
			t.Fatal("repeated password")
		}
		seen[p] = true
	}
}

func TestLoginAndAuthenticate(t *testing.T) {
	svc, st, _ := setup(t)
	ctx := context.Background()

	tok, err := svc.Login(ctx, "techniker", "richtiges-passwort", "android")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok.AccessToken, accessPrefix) || !strings.HasPrefix(tok.RefreshToken, refreshPrefix) || tok.AccessTTL != AccessTTL {
		t.Fatalf("tokens %+v", tok)
	}
	id, err := svc.Authenticate(ctx, tok.AccessToken)
	if err != nil || id.UserID != "u1" || id.Username != "Techniker" {
		t.Fatalf("authenticate: %+v, %v", id, err)
	}
	// The refresh token is no access token.
	if _, err := svc.Authenticate(ctx, tok.RefreshToken); err != ErrInvalidToken {
		t.Fatalf("refresh token accepted as access token: %v", err)
	}

	for _, tc := range []struct{ user, pw string }{
		{"techniker", "falsch"},
		{"niemand", "richtiges-passwort"},
		{"gesperrt", "richtiges-passwort"},
	} {
		if _, err := svc.Login(ctx, tc.user, tc.pw, "android"); err != ErrInvalidCredentials {
			t.Fatalf("%s/%s: %v", tc.user, tc.pw, err)
		}
	}
	want := "login:ok,login:fail,login:fail,login:fail"
	if got := strings.Join(st.audits, ","); got != want {
		t.Fatalf("audit %q, want %q", got, want)
	}
}

func TestAccessTokenExpires(t *testing.T) {
	svc, _, c := setup(t)
	ctx := context.Background()
	tok, _ := svc.Login(ctx, "techniker", "richtiges-passwort", "windows")
	c.t = c.t.Add(AccessTTL + time.Second)
	if _, err := svc.Authenticate(ctx, tok.AccessToken); err != ErrInvalidToken {
		t.Fatalf("expired token accepted: %v", err)
	}
	// A refresh brings the device back.
	tok2, err := svc.Refresh(ctx, tok.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, tok2.AccessToken); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshRotationAndReuse(t *testing.T) {
	svc, st, _ := setup(t)
	ctx := context.Background()
	tok, _ := svc.Login(ctx, "techniker", "richtiges-passwort", "linux")

	tok2, err := svc.Refresh(ctx, tok.RefreshToken)
	if err != nil || tok2.RefreshToken == tok.RefreshToken {
		t.Fatalf("refresh: %+v, %v", tok2, err)
	}
	if _, err := svc.Authenticate(ctx, tok.AccessToken); err != ErrInvalidToken {
		t.Fatal("old access token still valid after refresh")
	}
	// Someone presents the old refresh token: the whole session ends.
	if _, err := svc.Refresh(ctx, tok.RefreshToken); err != ErrInvalidToken {
		t.Fatalf("reused token: %v", err)
	}
	if _, err := svc.Authenticate(ctx, tok2.AccessToken); err != ErrInvalidToken {
		t.Fatal("session survived token reuse")
	}
	if !strings.Contains(strings.Join(st.audits, ","), "refresh_reused:fail") {
		t.Fatalf("reuse not audited: %v", st.audits)
	}
	for _, bad := range []string{"", "qlr_", "qlr_short", tok.AccessToken, "qla_" + strings.Repeat("A", 43)} {
		if _, err := svc.Refresh(ctx, bad); err != ErrInvalidToken {
			t.Fatalf("refresh with %q: %v", bad, err)
		}
	}
}

func TestLogout(t *testing.T) {
	svc, st, _ := setup(t)
	ctx := context.Background()
	tok, _ := svc.Login(ctx, "techniker", "richtiges-passwort", "macos")
	id, _ := svc.Authenticate(ctx, tok.AccessToken)
	if err := svc.Logout(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, tok.AccessToken); err != ErrInvalidToken {
		t.Fatal("token valid after logout")
	}
	if _, err := svc.Refresh(ctx, tok.RefreshToken); err != ErrInvalidToken {
		t.Fatal("refresh after logout")
	}
	if st.audits[len(st.audits)-1] != "logout:ok" {
		t.Fatalf("audits %v", st.audits)
	}
}
