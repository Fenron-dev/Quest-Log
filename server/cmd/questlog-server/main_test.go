package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"
)

func runCmd(t *testing.T, env map[string]string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(context.Background(), args, func(k string) string { return env[k] }, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestUsageAndConfigErrors(t *testing.T) {
	if code, out, _ := runCmd(t, nil, "help"); code != 0 || !strings.Contains(out, "user add") {
		t.Fatalf("help: %d %q", code, out)
	}
	if code, _, _ := runCmd(t, nil, "frobnicate"); code != 2 {
		t.Fatalf("unknown command: %d", code)
	}
	code, _, errOut := runCmd(t, map[string]string{"QUESTLOG_DATABASE_URL": "postgres://db.example.com/questlog"})
	if code != 2 || !strings.Contains(errOut, "TLS is required") {
		t.Fatalf("serve without TLS: %d %q", code, errOut)
	}
	if code, _, errOut := runCmd(t, nil, "migrate"); code != 2 || !strings.Contains(errOut, "QUESTLOG_DATABASE_URL") {
		t.Fatalf("migrate without db: %d %q", code, errOut)
	}
	if code, _, _ := runCmd(t, nil, "user", "add"); code != 2 {
		t.Fatalf("user add without name: %d", code)
	}
	if code, _, errOut := runCmd(t, nil, "user", "add", "drop table;"); code != 2 || !strings.Contains(errOut, "Benutzername") {
		t.Fatalf("bad username: %d %q", code, errOut)
	}
}

func TestDropAddresses(t *testing.T) {
	var buf bytes.Buffer
	d := &dropAddresses{logger: slog.New(slog.NewTextHandler(&buf, nil))}
	_, _ = io.WriteString(d, "http: TLS handshake error from 198.51.100.4:51234: remote error: tls: bad certificate\n")
	_, _ = io.WriteString(d, "http: TLS handshake error from [2001:db8::1]:443: EOF\n")
	_, _ = io.WriteString(d, "http: superfluous response.WriteHeader call\n")
	got := buf.String()
	if strings.Contains(got, "198.51.100.4") || strings.Contains(got, "2001:db8") {
		t.Fatalf("address logged: %s", got)
	}
	if !strings.Contains(got, "TLS handshake error: remote error: tls: bad certificate") || !strings.Contains(got, "superfluous") {
		t.Fatalf("message lost: %s", got)
	}
}

// TestUserCommands needs PostgreSQL (QUESTLOG_TEST_DATABASE_URL, set in CI).
func TestUserCommands(t *testing.T) {
	url := os.Getenv("QUESTLOG_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("QUESTLOG_TEST_DATABASE_URL not set; database tests run in CI")
	}
	env := map[string]string{"QUESTLOG_DATABASE_URL": url}
	name := "cli-test-" + strings.ReplaceAll(t.Name(), "/", "-")

	code, out, errOut := runCmd(t, env, "user", "add", name)
	if code != 0 {
		t.Fatalf("add: %d %q", code, errOut)
	}
	pw := regexp.MustCompile(`[a-z2-9]{5}(-[a-z2-9]{5}){3}`).FindString(out)
	if pw == "" {
		t.Fatalf("no password printed: %q", out)
	}
	if code, _, errOut := runCmd(t, env, "user", "add", strings.ToUpper(name)); code != 1 || !strings.Contains(errOut, "gibt es schon") {
		t.Fatalf("duplicate: %d %q", code, errOut)
	}
	code, out2, _ := runCmd(t, env, "user", "reset-password", name)
	if code != 0 || strings.Contains(out2, pw) {
		t.Fatalf("reset: %d %q", code, out2)
	}
	if code, _, _ := runCmd(t, env, "user", "reset-password", "niemand-"+name); code != 1 {
		t.Fatalf("reset unknown: %d", code)
	}
	if code, _, _ := runCmd(t, env, "healthcheck"); code != 0 {
		t.Fatalf("healthcheck: %d", code)
	}
}
