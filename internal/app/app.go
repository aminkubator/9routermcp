// Package app wires the MCP server into one HTTP(S) server with token auth.
package app

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"9routermcp/internal/audit"
	"9routermcp/internal/auth"
	"9routermcp/internal/config"
	"9routermcp/internal/mcpserver"
	"9routermcp/internal/router"
	"9routermcp/internal/webui"
)

// Server is a configured HTTP server.
type Server struct {
	cfg      *config.Config
	log      *slog.Logger
	aud      *audit.Logger
	http     *http.Server
	ln       net.Listener
	ui       *http.Server // nil without -ui-addr
	uiLn     net.Listener
	Token    string
	TokenNew bool
}

// New builds a Server from cfg without starting it.
func New(cfg *config.Config, version string, logger *slog.Logger) (*Server, error) {
	s := &Server{cfg: cfg, log: logger, Token: cfg.Token}
	if s.Token == "" {
		var b [24]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, err
		}
		s.Token, s.TokenNew = hex.EncodeToString(b[:]), true
	}
	var err error
	if cfg.AllowWrite || cfg.AllowUpdate {
		if s.aud, err = audit.Open(cfg.AuditFile); err != nil {
			return nil, err
		}
	}
	rc, err := RouterClient(cfg)
	if err != nil {
		return nil, err
	}
	deps := mcpserver.Deps{
		Router: rc, Audit: s.aud, Logger: logger, StateDir: filepath.Dir(cfg.AuditFile),
		AllowWrite: cfg.AllowWrite, AllowUpdate: cfg.AllowUpdate,
	}
	mcpSrv := mcpserver.New(deps, version)
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv },
		// Stateless: no Mcp-Session-Id, so clients keep working across a restart of
		// this server (ZeroClaw does not open a new session after "session not found").
		&mcp.StreamableHTTPOptions{Logger: logger, Stateless: true})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.Handle("/mcp", auth.New(s.Token, "9routermcp").Protect(mcpHandler))
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	if cfg.UIAddr != "" {
		s.ui = &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: webui.Handler(webui.Options{
			Deps: deps, Token: s.Token, AuditFile: cfg.AuditFile, AgentCombos: cfg.AgentCombos, AllowWrite: cfg.AllowWrite,
		})}
	}
	return s, nil
}

// RouterClient returns a 9router client authenticated with the CLI token.
func RouterClient(cfg *config.Config) (*router.Client, error) {
	tok := cfg.RouterToken
	if tok == "" {
		var err error
		// shortcut: token derived once at start; restart 9routermcp if 9router's cli-secret is regenerated.
		if tok, err = router.CLIToken(cfg.DataDir); err != nil {
			return nil, fmt.Errorf("%w (set -data-dir or NINEROUTERMCP_ROUTER_TOKEN)", err)
		}
	}
	rc := router.New(cfg.RouterURL, tok)
	rc.APIKey = cfg.RouterAPIKey
	return rc, nil
}

// Start listens and serves in the background.
func (s *Server) Start() error {
	ln, err := listen(s.cfg.Addr)
	if err != nil {
		return err
	}
	if s.cfg.TLSCert != "" {
		cert, err := tls.LoadX509KeyPair(s.cfg.TLSCert, s.cfg.TLSKey)
		if err != nil {
			ln.Close()
			return fmt.Errorf("load TLS certificate: %w", err)
		}
		ln = tls.NewListener(ln, &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	} else if host, _, _ := net.SplitHostPort(s.cfg.Addr); !isPrivate(host) {
		s.log.Warn("plain HTTP on a public or wildcard address; the token travels unencrypted. Use -tls-cert or a VPN (Tailscale/WireGuard)", "addr", s.cfg.Addr)
	}
	s.ln = ln
	if s.ui != nil {
		if s.uiLn, err = listen(s.cfg.UIAddr); err != nil {
			ln.Close()
			return fmt.Errorf("web UI: %w", err)
		}
		go s.serve(s.ui, s.uiLn)
	}
	go s.serve(s.http, ln)
	return nil
}

func (s *Server) serve(h *http.Server, ln net.Listener) {
	if err := h.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		s.log.Error("http server stopped", "addr", ln.Addr(), "err", err)
	}
}

// Shutdown stops the server and closes the audit log.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.http.Shutdown(ctx)
	if s.ui != nil {
		err = errors.Join(err, s.ui.Shutdown(ctx))
	}
	_ = s.aud.Close()
	return err
}

// Addr is the actual listen address.
func (s *Server) Addr() string {
	if s.ln != nil {
		return s.ln.Addr().String()
	}
	return s.cfg.Addr
}

// UIAddr is the web UI's listen address, empty when it is off.
func (s *Server) UIAddr() string {
	if s.uiLn != nil {
		return s.uiLn.Addr().String()
	}
	return ""
}

// isPrivate: loopback and the Docker bridge / LAN ranges, where ZeroClaw reaches the host.
func isPrivate(host string) bool {
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return config.Loopback(host) || ip != nil && ip.IsPrivate()
}
