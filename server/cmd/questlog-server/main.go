// Command questlog-server runs the Quest-Log server and manages its users.
//
// Usage:
//
//	questlog-server [serve]                      start the server
//	questlog-server migrate                      update the database schema
//	questlog-server user add <name>              create a user, print a password
//	questlog-server user reset-password <name>   new password, end all sessions
//	questlog-server healthcheck                  exit 0 if the database answers
//
// Configuration comes from environment variables; see server/.env.example.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/Fenron-dev/Quest-Log/server/internal/auth"
	"github.com/Fenron-dev/Quest-Log/server/internal/config"
	"github.com/Fenron-dev/Quest-Log/server/internal/httpapi"
	"github.com/Fenron-dev/Quest-Log/server/internal/itflow"
	"github.com/Fenron-dev/Quest-Log/server/internal/itflowsync"
	"github.com/Fenron-dev/Quest-Log/server/internal/store"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

const usage = `Aufruf:
  questlog-server [serve]                      Server starten
  questlog-server migrate                      Datenbankschema aktualisieren
  questlog-server user add <name>              Benutzer anlegen, Passwort ausgeben
  questlog-server user reset-password <name>   neues Passwort, alle Sitzungen beenden
  questlog-server healthcheck                  Exit-Code 0, wenn die Datenbank antwortet
`

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cmd := "serve"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		return serve(ctx, getenv, stdout, stderr)
	case "migrate":
		return withDB(ctx, getenv, stderr, func(db *store.DB) int {
			n, err := db.Migrate(ctx)
			if err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
			fmt.Fprintf(stdout, "%d Migration(en) ausgeführt.\n", n)
			return 0
		})
	case "user":
		return userCommand(ctx, args, getenv, stdout, stderr)
	case "healthcheck":
		return withDB(ctx, getenv, stderr, func(db *store.DB) int { return 0 })
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprint(stderr, usage)
	return 2
}

// withDB opens the database named by QUESTLOG_DATABASE_URL for a command.
func withDB(ctx context.Context, getenv func(string) string, stderr io.Writer, fn func(*store.DB) int) int {
	url := getenv("QUESTLOG_DATABASE_URL")
	if url == "" {
		fmt.Fprintln(stderr, "Bitte QUESTLOG_DATABASE_URL setzen.")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := store.Open(ctx, url)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer db.Close()
	return fn(db)
}

var validUsername = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,99}$`)

func userCommand(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) != 2 || (args[0] != "add" && args[0] != "reset-password") {
		fmt.Fprint(stderr, usage)
		return 2
	}
	action, name := args[0], args[1]
	if !validUsername.MatchString(name) {
		fmt.Fprintln(stderr, "Der Benutzername darf nur Buchstaben, Ziffern und . _ @ - enthalten (höchstens 100 Zeichen).")
		return 2
	}
	return withDB(ctx, getenv, stderr, func(db *store.DB) int {
		if _, err := db.Migrate(ctx); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		password, err := auth.GeneratePassword()
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		hash, err := auth.HashPassword(password)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		var userID string
		switch action {
		case "add":
			userID = store.NewID()
			err = db.CreateUser(ctx, userID, name, hash)
			if errors.Is(err, store.ErrConflict) {
				fmt.Fprintln(stderr, "Diesen Benutzer gibt es schon. Neues Passwort mit: questlog-server user reset-password", name)
				return 1
			}
		case "reset-password":
			userID, err = db.SetPassword(ctx, name, hash, time.Now())
			if errors.Is(err, store.ErrNotFound) {
				fmt.Fprintln(stderr, "Diesen Benutzer gibt es nicht.")
				return 1
			}
		}
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		_ = db.Audit(ctx, userID, "user_"+action, true)
		fmt.Fprintf(stdout, "Passwort für %s: %s\n", name, password)
		fmt.Fprintln(stdout, "Bitte jetzt notieren (z. B. im Passwort-Manager). Es wird nicht noch einmal angezeigt.")
		return 0
	})
}

func serve(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := config.Load(getenv)
	if err != nil {
		fmt.Fprintln(stderr, "Konfiguration unvollständig:")
		fmt.Fprintln(stderr, err)
		return 2
	}
	logger := slog.New(slog.NewJSONHandler(stdout, nil))

	startCtx, cancel := context.WithTimeout(ctx, time.Minute)
	db, err := store.Open(startCtx, cfg.DatabaseURL)
	if err != nil {
		cancel()
		logger.Error("database unavailable", "err", err)
		return 1
	}
	defer db.Close()
	n, err := db.Migrate(startCtx)
	cancel()
	if err != nil {
		logger.Error("migration failed", "err", err)
		return 1
	}
	logger.Info("database ready", "migrations_applied", n)

	// A nil interface, not a nil *Service, when ITFlow is not configured.
	var itflowAPI httpapi.ITFlow
	if cfg.ITFlowEnabled() {
		client, err := itflow.New(cfg.ITFlowURL, cfg.ITFlowAPIKey, nil)
		if err != nil {
			logger.Error("itflow configuration", "err", err)
			return 2
		}
		svc := itflowsync.New(client, db, logger, cfg.ITFlowPoll, nil)
		go svc.Run(ctx)
		itflowAPI = svc
		logger.Info("itflow sync enabled", "interval", cfg.ITFlowPoll.String())
	}

	handler := httpapi.New(httpapi.Options{
		Auth:           auth.NewService(db, logger, nil),
		ITFlow:         itflowAPI,
		Logger:         logger,
		TrustedProxies: cfg.TrustedProxies,
		HSTS:           true,
	})
	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ErrorLog:          log.New(&dropAddresses{logger: logger}, "", 0),
	}

	go housekeeping(ctx, db, logger)

	errc := make(chan error, 1)
	go func() {
		logger.Info("listening", "addr", cfg.ListenAddr, "tls", tlsMode(cfg))
		if cfg.TLSDirect() {
			errc <- srv.ListenAndServeTLS(cfg.TLSCertFile, cfg.TLSKeyFile)
		} else {
			errc <- srv.ListenAndServe()
		}
	}()

	select {
	case err := <-errc:
		logger.Error("server stopped", "err", err)
		return 1
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelShutdown()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		logger.Error("shutdown", "err", err)
		return 1
	}
	return 0
}

func tlsMode(cfg config.Config) string {
	if cfg.TLSDirect() {
		return "direct"
	}
	return "proxy"
}

// housekeeping removes old sessions and audit entries every six hours.
func housekeeping(ctx context.Context, db *store.DB, logger *slog.Logger) {
	t := time.NewTicker(6 * time.Hour)
	defer t.Stop()
	for {
		if err := db.Cleanup(ctx, time.Now()); err != nil && ctx.Err() == nil {
			logger.Error("cleanup failed", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// dropAddresses forwards net/http's own log lines without the client
// addresses they contain (e.g. "TLS handshake error from 1.2.3.4:5").
type dropAddresses struct {
	logger *slog.Logger
}

func (d *dropAddresses) Write(p []byte) (int, error) {
	msg := string(bytes.TrimSpace(p))
	if i := bytes.Index(p, []byte(" from ")); i >= 0 {
		if j := bytes.Index(p[i+6:], []byte(": ")); j >= 0 {
			msg = string(p[:i]) + string(bytes.TrimSpace(p[i+6+j:]))
		} else {
			msg = string(p[:i])
		}
	}
	d.logger.Warn("http server", "msg", msg)
	return len(p), nil
}
