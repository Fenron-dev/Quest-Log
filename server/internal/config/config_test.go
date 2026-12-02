package config

import (
	"strings"
	"testing"
	"time"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadDirectTLS(t *testing.T) {
	c, err := Load(env(map[string]string{
		"QUESTLOG_DATABASE_URL": "postgres://questlog@db.example.com/questlog",
		"QUESTLOG_TLS_CERT":     "/etc/questlog/cert.pem",
		"QUESTLOG_TLS_KEY":      "/etc/questlog/key.pem",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !c.TLSDirect() || c.ListenAddr != ":8443" || c.ITFlowEnabled() || c.ITFlowPoll != 10*time.Minute {
		t.Fatalf("unexpected config %+v", c)
	}
}

func TestLoadBehindProxy(t *testing.T) {
	c, err := Load(env(map[string]string{
		"QUESTLOG_DATABASE_URL":    "postgres://questlog@db.example.com/questlog",
		"QUESTLOG_TLS_BY_PROXY":    "true",
		"QUESTLOG_TRUSTED_PROXIES": "10.0.0.0/8, 192.0.2.7",
		"QUESTLOG_LISTEN":          "127.0.0.1:9000",
		"ITFLOW_URL":               "https://itflow.example.com",
		"ITFLOW_API_KEY":           "placeholder",
		"ITFLOW_POLL_INTERVAL":     "5m",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if c.TLSDirect() || !c.TLSByProxy || c.ListenAddr != "127.0.0.1:9000" {
		t.Fatalf("unexpected config %+v", c)
	}
	if len(c.TrustedProxies) != 2 || c.TrustedProxies[1].String() != "192.0.2.7/32" {
		t.Fatalf("proxies %v", c.TrustedProxies)
	}
	if !c.ITFlowEnabled() || c.ITFlowPoll != 5*time.Minute {
		t.Fatalf("itflow %+v", c)
	}
}

func TestLoadRejects(t *testing.T) {
	base := func() map[string]string {
		return map[string]string{
			"QUESTLOG_DATABASE_URL": "postgres://questlog@db.example.com/questlog",
			"QUESTLOG_TLS_BY_PROXY": "true",
		}
	}
	cases := map[string]struct {
		change func(map[string]string)
		want   string
	}{
		"no database":       {func(m map[string]string) { delete(m, "QUESTLOG_DATABASE_URL") }, "QUESTLOG_DATABASE_URL"},
		"no tls":            {func(m map[string]string) { delete(m, "QUESTLOG_TLS_BY_PROXY") }, "TLS is required"},
		"cert without key":  {func(m map[string]string) { delete(m, "QUESTLOG_TLS_BY_PROXY"); m["QUESTLOG_TLS_CERT"] = "c" }, "together"},
		"cert and proxy":    {func(m map[string]string) { m["QUESTLOG_TLS_CERT"] = "c"; m["QUESTLOG_TLS_KEY"] = "k" }, "not both"},
		"bad bool":          {func(m map[string]string) { m["QUESTLOG_TLS_BY_PROXY"] = "maybe" }, "not a boolean"},
		"bad proxy":         {func(m map[string]string) { m["QUESTLOG_TRUSTED_PROXIES"] = "nope" }, "QUESTLOG_TRUSTED_PROXIES"},
		"itflow half":       {func(m map[string]string) { m["ITFLOW_URL"] = "https://itflow.example.com" }, "ITFLOW_API_KEY"},
		"poll too short":    {func(m map[string]string) { m["ITFLOW_POLL_INTERVAL"] = "10s" }, "between"},
		"poll not duration": {func(m map[string]string) { m["ITFLOW_POLL_INTERVAL"] = "often" }, "ITFLOW_POLL_INTERVAL"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			m := base()
			tc.change(m)
			_, err := Load(env(m))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestProxiesNeedProxyMode(t *testing.T) {
	_, err := Load(env(map[string]string{
		"QUESTLOG_DATABASE_URL":    "postgres://questlog@db.example.com/questlog",
		"QUESTLOG_TLS_CERT":        "c",
		"QUESTLOG_TLS_KEY":         "k",
		"QUESTLOG_TRUSTED_PROXIES": "10.0.0.1",
	}))
	if err == nil || !strings.Contains(err.Error(), "only applies") {
		t.Fatalf("got %v", err)
	}
}
