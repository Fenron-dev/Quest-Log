package store

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// testDB opens a database in a schema of its own. The tests need a
// PostgreSQL server: set QUESTLOG_TEST_DATABASE_URL (the CI does).
func testDB(t *testing.T) *DB {
	t.Helper()
	base := os.Getenv("QUESTLOG_TEST_DATABASE_URL")
	if base == "" {
		t.Skip("QUESTLOG_TEST_DATABASE_URL not set; database tests run in CI")
	}
	ctx := context.Background()
	admin, err := Open(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	schema := "test_" + strings.ReplaceAll(NewID(), "-", "")
	if _, err := admin.pool.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.pool.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
	})

	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestMigrateIsIdempotent(t *testing.T) {
	db := testDB(t)
	n, err := db.Migrate(context.Background())
	if err != nil || n != 0 {
		t.Fatalf("second run applied %d, err %v", n, err)
	}
}

func TestUsers(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	id := NewID()
	if err := db.CreateUser(ctx, id, "Techniker", "hash-1"); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateUser(ctx, NewID(), "techniker", "hash-2"); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate name: %v", err)
	}
	u, err := db.UserByUsername(ctx, "TECHNIKER")
	if err != nil || u.ID != id || u.PasswordHash != "hash-1" || u.Disabled {
		t.Fatalf("lookup: %+v, %v", u, err)
	}
	if _, err := db.UserByUsername(ctx, "niemand"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing user: %v", err)
	}
	if _, err := db.SetPassword(ctx, "niemand", "x", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reset missing user: %v", err)
	}
}

func TestSessionsRotateAndReuse(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	uid := NewID()
	if err := db.CreateUser(ctx, uid, "techniker", "hash"); err != nil {
		t.Fatal(err)
	}
	sid := NewID()
	if err := db.CreateSession(ctx, NewSession{
		ID: sid, UserID: uid, Device: "android",
		AccessHash: []byte("a1"), AccessExpires: now.Add(15 * time.Minute),
		RefreshHash: []byte("r1"), RefreshExpires: now.Add(24 * time.Hour),
		Now: now,
	}); err != nil {
		t.Fatal(err)
	}

	s, err := db.SessionByAccess(ctx, []byte("a1"), now)
	if err != nil || s.SessionID != sid || s.UserID != uid || s.Username != "techniker" {
		t.Fatalf("access lookup: %+v, %v", s, err)
	}
	if _, err := db.SessionByAccess(ctx, []byte("a1"), now.Add(16*time.Minute)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired access token: %v", err)
	}

	rot := Rotation{
		OldRefreshHash: []byte("r1"),
		AccessHash:     []byte("a2"), AccessExpires: now.Add(15 * time.Minute),
		RefreshHash: []byte("r2"), RefreshExpires: now.Add(24 * time.Hour),
		Now: now,
	}
	if s, err := db.Rotate(ctx, rot); err != nil || s.SessionID != sid {
		t.Fatalf("rotate: %+v, %v", s, err)
	}
	if _, err := db.SessionByAccess(ctx, []byte("a1"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("old access token still valid: %v", err)
	}
	if _, err := db.SessionByAccess(ctx, []byte("a2"), now); err != nil {
		t.Fatalf("new access token: %v", err)
	}

	// The exchanged refresh token comes back: the session ends.
	s, err = db.Rotate(ctx, Rotation{OldRefreshHash: []byte("r1"), AccessHash: []byte("a3"), RefreshHash: []byte("r3"), Now: now})
	if !errors.Is(err, ErrTokenReused) || s.UserID != uid {
		t.Fatalf("reuse: %+v, %v", s, err)
	}
	if _, err := db.SessionByAccess(ctx, []byte("a2"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session survived reuse: %v", err)
	}
	if _, err := db.Rotate(ctx, Rotation{OldRefreshHash: []byte("r2"), AccessHash: []byte("a4"), RefreshHash: []byte("r4"), Now: now}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked session rotated: %v", err)
	}
	if _, err := db.Rotate(ctx, Rotation{OldRefreshHash: []byte("unknown"), Now: now}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}
}

func TestSetPasswordRevokesSessions(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	uid := NewID()
	if err := db.CreateUser(ctx, uid, "techniker", "old"); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, NewSession{
		ID: NewID(), UserID: uid, Device: "windows",
		AccessHash: []byte("a"), AccessExpires: now.Add(time.Hour),
		RefreshHash: []byte("r"), RefreshExpires: now.Add(time.Hour), Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	id, err := db.SetPassword(ctx, "Techniker", "new", now)
	if err != nil || id != uid {
		t.Fatalf("set password: %q, %v", id, err)
	}
	if _, err := db.SessionByAccess(ctx, []byte("a"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session survived password change: %v", err)
	}
	u, _ := db.UserByUsername(ctx, "techniker")
	if u.PasswordHash != "new" {
		t.Fatalf("hash not replaced")
	}
}

func TestAuditAndCleanup(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	uid := NewID()
	if err := db.CreateUser(ctx, uid, "techniker", "h"); err != nil {
		t.Fatal(err)
	}
	if err := db.Audit(ctx, uid, "login", true); err != nil {
		t.Fatal(err)
	}
	if err := db.Audit(ctx, "", "login", false); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSession(ctx, NewSession{
		ID: NewID(), UserID: uid, Device: "linux",
		AccessHash: []byte("a"), AccessExpires: now.AddDate(0, 0, -40),
		RefreshHash: []byte("r"), RefreshExpires: now.AddDate(0, 0, -31), Now: now.AddDate(0, 0, -60),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Cleanup(ctx, now); err != nil {
		t.Fatal(err)
	}
	var sessions, audits int
	_ = db.pool.QueryRow(ctx, "SELECT count(*) FROM sessions").Scan(&sessions)
	_ = db.pool.QueryRow(ctx, "SELECT count(*) FROM audit_log").Scan(&audits)
	if sessions != 0 || audits != 2 {
		t.Fatalf("after cleanup: %d sessions, %d audit entries", sessions, audits)
	}
}

func TestNewID(t *testing.T) {
	a, b := NewID(), NewID()
	if a == b || len(a) != 36 || a[14] != '4' || !bytes.ContainsAny([]byte{a[19]}, "89ab") {
		t.Fatalf("ids %q %q", a, b)
	}
}
