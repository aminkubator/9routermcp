// Package config reads the server settings from flags and environment.
// Priority: flag > environment > default. Tokens should come from the
// environment so they stay out of the process list.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config is the full server configuration.
type Config struct {
	Addr    string
	TLSCert string
	TLSKey  string
	Token   string // bearer token MCP clients must send
	UIAddr  string // web UI listen address (loopback only); empty = no UI

	RouterURL    string // 9router base URL
	DataDir      string // 9router data dir, to derive the CLI token
	RouterToken  string // explicit 9router CLI token (when the data dir is not readable)
	RouterAPIKey string // 9router API key for /v1 (model tool tests) when 9router requires one

	AllowWrite  bool // combos, models, aliases, provider toggles, cooldowns, routing settings
	AllowUpdate bool // update_9router
	AuditFile   string

	AgentCombos []string // maintain-combos: combos whose members must pass a tool call
}

// Usage is the help text.
const Usage = `9routermcp - MCP server to inspect and manage a 9router AI proxy

Usage:
  9routermcp serve [flags]
  9routermcp maintain-combos [flags]   test combo models once; combos keep only
                                       working ones, recovered models come back
                                       (state: combos.json next to -audit-file)
  -agent-combos  comma list of combos for agents: members must make a real
                 tool call, and strong tool-capable models of providers the
                 combo lacks are added (maintain-combos)    NINEROUTERMCP_AGENT_COMBOS
  9routermcp version | help

Connection (MCP side):
  -addr          listen address (default 127.0.0.1:8092). For ZeroClaw in Docker on
                 Linux use the bridge address, e.g. 172.17.0.1:8092    NINEROUTERMCP_ADDR
  -tls-cert/-tls-key serve HTTPS            NINEROUTERMCP_TLS_CERT / NINEROUTERMCP_TLS_KEY
  -token         bearer token for MCP clients; generated when empty    NINEROUTERMCP_TOKEN
  -ui-addr       web UI on a loopback address, e.g. 127.0.0.1:8094; log in with
                 the MCP token (default off)                            NINEROUTERMCP_UI_ADDR

9router side:
  -router-url    9router base URL (default http://127.0.0.1:20128)    NINEROUTERMCP_ROUTER_URL
  -data-dir      9router data dir; the CLI token is derived from it like the 9router
                 CLI does (default ~/.9router)                          NINEROUTERMCP_DATA_DIR
  -router-token  9router CLI token, instead of -data-dir                NINEROUTERMCP_ROUTER_TOKEN
  NINEROUTERMCP_ROUTER_API_KEY  9router API key, sent only to /v1 (tool-call tests),
                 when 9router's "require API key" is on (env only: keeps it out of ps)

What the AI may change (reading is always on):
  -allow-write   combos, model enable/disable, aliases, provider active/priority,
                 cooldowns, routing strategy settings                   NINEROUTERMCP_ALLOW_WRITE
  -allow-update  update_9router (installs the latest 9router and restarts it)
                                                                        NINEROUTERMCP_ALLOW_UPDATE
  -audit-file    JSON-lines audit of changing actions
                 (default ~/.local/state/9routermcp/audit.jsonl)        NINEROUTERMCP_AUDIT_FILE
`

// Parse reads configuration from args and the given environment lookup.
func Parse(args []string, env func(string) string, errOut io.Writer) (*Config, error) {
	e := func(k, def string) string {
		if v := strings.TrimSpace(env("NINEROUTERMCP_" + k)); v != "" {
			return v
		}
		return def
	}
	home, _ := os.UserHomeDir()
	c := &Config{}
	fs := flag.NewFlagSet("9routermcp serve", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.StringVar(&c.Addr, "addr", e("ADDR", "127.0.0.1:8092"), "")
	fs.StringVar(&c.TLSCert, "tls-cert", e("TLS_CERT", ""), "")
	fs.StringVar(&c.TLSKey, "tls-key", e("TLS_KEY", ""), "")
	fs.StringVar(&c.Token, "token", e("TOKEN", ""), "")
	fs.StringVar(&c.UIAddr, "ui-addr", e("UI_ADDR", ""), "")
	fs.StringVar(&c.RouterURL, "router-url", e("ROUTER_URL", "http://127.0.0.1:20128"), "")
	fs.StringVar(&c.DataDir, "data-dir", e("DATA_DIR", filepath.Join(home, ".9router")), "")
	fs.StringVar(&c.RouterToken, "router-token", e("ROUTER_TOKEN", ""), "")
	c.RouterAPIKey = e("ROUTER_API_KEY", "")
	fs.BoolVar(&c.AllowWrite, "allow-write", envBool(env("NINEROUTERMCP_ALLOW_WRITE")), "")
	fs.BoolVar(&c.AllowUpdate, "allow-update", envBool(env("NINEROUTERMCP_ALLOW_UPDATE")), "")
	fs.StringVar(&c.AuditFile, "audit-file", e("AUDIT_FILE", filepath.Join(home, ".local", "state", "9routermcp", "audit.jsonl")), "")
	agents := fs.String("agent-combos", e("AGENT_COMBOS", ""), "")
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	for _, n := range strings.Split(*agents, ",") {
		if n = strings.TrimSpace(n); n != "" {
			c.AgentCombos = append(c.AgentCombos, n)
		}
	}
	if fs.NArg() > 0 {
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return nil, errors.New("-tls-cert and -tls-key must be set together")
	}
	if host, _, err := net.SplitHostPort(c.UIAddr); c.UIAddr != "" && (err != nil || !Loopback(host)) {
		return nil, fmt.Errorf("-ui-addr must be a loopback address such as 127.0.0.1:8094, got %q", c.UIAddr)
	}
	if u, err := url.Parse(c.RouterURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("-router-url must be an http(s) URL, got %q", c.RouterURL)
	}
	return c, nil
}

func envBool(v string) bool {
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	return err == nil && b
}

// Loopback reports whether host (no port; IPv6 with or without brackets) is this machine only.
func Loopback(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return host == "localhost" || ip != nil && ip.IsLoopback()
}
