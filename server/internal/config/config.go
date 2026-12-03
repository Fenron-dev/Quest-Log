// Package config reads the server configuration from environment variables.
// Nothing secret has a default; addresses and keys only come from the
// environment of the running server.
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"
)

// Config is the validated server configuration.
type Config struct {
	// ListenAddr is the address the HTTP server binds to.
	ListenAddr string
	// TLSCertFile and TLSKeyFile make the server terminate TLS itself.
	TLSCertFile string
	TLSKeyFile  string
	// TLSByProxy states that a reverse proxy in front terminates TLS. The
	// server then speaks plain HTTP to that proxy only.
	TLSByProxy bool
	// TrustedProxies are the proxy addresses whose X-Forwarded-For header is
	// believed. Without them the peer address is the client address.
	TrustedProxies []netip.Prefix

	// DatabaseURL is the PostgreSQL connection string.
	DatabaseURL string

	// ITFlowURL and ITFlowAPIKey enable the ITFlow connection. Both or
	// neither must be set.
	ITFlowURL    string
	ITFlowAPIKey string
	// ITFlowPoll is how often clients and tickets are read from ITFlow.
	ITFlowPoll time.Duration
}

// ITFlowEnabled reports whether an ITFlow connection is configured.
func (c Config) ITFlowEnabled() bool { return c.ITFlowURL != "" }

// TLSDirect reports whether the server terminates TLS itself.
func (c Config) TLSDirect() bool { return c.TLSCertFile != "" }

const (
	defaultPoll = 10 * time.Minute
	minPoll     = time.Minute
	maxPoll     = 24 * time.Hour
)

// Load reads and validates the configuration. getenv is os.Getenv in
// production and a map lookup in tests.
func Load(getenv func(string) string) (Config, error) {
	get := func(k string) string { return strings.TrimSpace(getenv(k)) }
	c := Config{
		ListenAddr:   get("QUESTLOG_LISTEN"),
		TLSCertFile:  get("QUESTLOG_TLS_CERT"),
		TLSKeyFile:   get("QUESTLOG_TLS_KEY"),
		DatabaseURL:  get("QUESTLOG_DATABASE_URL"),
		ITFlowURL:    get("ITFLOW_URL"),
		ITFlowAPIKey: get("ITFLOW_API_KEY"),
		ITFlowPoll:   defaultPoll,
	}
	var errs []error

	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("QUESTLOG_DATABASE_URL is required"))
	}

	proxy, err := parseBool(get("QUESTLOG_TLS_BY_PROXY"))
	if err != nil {
		errs = append(errs, fmt.Errorf("QUESTLOG_TLS_BY_PROXY: %w", err))
	}
	c.TLSByProxy = proxy
	switch {
	case (c.TLSCertFile == "") != (c.TLSKeyFile == ""):
		errs = append(errs, errors.New("QUESTLOG_TLS_CERT and QUESTLOG_TLS_KEY must be set together"))
	case c.TLSCertFile != "" && c.TLSByProxy:
		errs = append(errs, errors.New("set either QUESTLOG_TLS_CERT/QUESTLOG_TLS_KEY or QUESTLOG_TLS_BY_PROXY, not both"))
	case c.TLSCertFile == "" && !c.TLSByProxy:
		errs = append(errs, errors.New("TLS is required: set QUESTLOG_TLS_CERT and QUESTLOG_TLS_KEY, or QUESTLOG_TLS_BY_PROXY=true behind a TLS-terminating proxy"))
	}

	if raw := get("QUESTLOG_TRUSTED_PROXIES"); raw != "" {
		prefixes, err := parsePrefixes(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("QUESTLOG_TRUSTED_PROXIES: %w", err))
		} else if !c.TLSByProxy {
			errs = append(errs, errors.New("QUESTLOG_TRUSTED_PROXIES only applies with QUESTLOG_TLS_BY_PROXY=true"))
		}
		c.TrustedProxies = prefixes
	}

	if c.ListenAddr == "" {
		if c.TLSDirect() {
			c.ListenAddr = ":8443"
		} else {
			c.ListenAddr = ":8080"
		}
	}

	if (c.ITFlowURL == "") != (c.ITFlowAPIKey == "") {
		errs = append(errs, errors.New("ITFLOW_URL and ITFLOW_API_KEY must be set together"))
	}
	if raw := get("ITFLOW_POLL_INTERVAL"); raw != "" {
		d, err := time.ParseDuration(raw)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("ITFLOW_POLL_INTERVAL: %w", err))
		case d < minPoll || d > maxPoll:
			errs = append(errs, fmt.Errorf("ITFLOW_POLL_INTERVAL must be between %s and %s", minPoll, maxPoll))
		default:
			c.ITFlowPoll = d
		}
	}

	return c, errors.Join(errs...)
}

func parseBool(s string) (bool, error) {
	switch strings.ToLower(s) {
	case "", "0", "false", "no", "off":
		return false, nil
	case "1", "true", "yes", "on":
		return true, nil
	}
	return false, fmt.Errorf("not a boolean: %q", s)
}

// parsePrefixes reads a comma separated list of CIDR ranges or single
// addresses.
func parsePrefixes(raw string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			p, err := netip.ParsePrefix(part)
			if err != nil {
				return nil, err
			}
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(part)
		if err != nil {
			return nil, err
		}
		a = a.Unmap()
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}
