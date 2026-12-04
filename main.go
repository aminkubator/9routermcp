// Command 9routermcp is an MCP server to inspect and manage a 9router AI proxy:
// versions and updates, providers and their models, active models, combos and routing.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"9routermcp/internal/app"
	"9routermcp/internal/audit"
	"9routermcp/internal/config"
	"9routermcp/internal/mcpserver"
)

// version is set at build time: -ldflags "-X main.version=..."
var version = "dev"

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && len(args[0]) > 0 && args[0][0] != '-' {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "serve":
		if err := serve(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Print(config.Usage)
				return
			}
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	case "maintain-combos":
		if err := maintainCombos(args); err != nil {
			fmt.Fprintln(os.Stderr, "error:", err)
			os.Exit(1)
		}
	case "version", "--version":
		fmt.Println("9routermcp", version)
	case "help", "-h", "--help":
		fmt.Print(config.Usage)
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", cmd, config.Usage)
		os.Exit(2)
	}
}

func serve(args []string) error {
	cfg, err := config.Parse(args, os.Getenv, os.Stderr)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	srv, err := app.New(cfg, version, logger)
	if err != nil {
		return err
	}
	if err := srv.Start(); err != nil {
		return err
	}
	banner(srv, cfg)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()

	logger.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(sctx)
}

// maintainCombos is one run of the periodic combo check (see deploy/9routermcp-combos.timer).
func maintainCombos(args []string) error {
	cfg, err := config.Parse(args, os.Getenv, os.Stderr)
	if err != nil {
		return err
	}
	rc, err := app.RouterClient(cfg)
	if err != nil {
		return err
	}
	aud, err := audit.Open(cfg.AuditFile)
	if err != nil {
		return err
	}
	defer aud.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := mcpserver.Deps{Router: rc, Audit: aud, StateDir: filepath.Dir(cfg.AuditFile)}.MaintainCombos(ctx, mcpserver.MaintainOpts{Agent: cfg.AgentCombos})
	fmt.Printf("tested %d models, %d failing\n", rep.Tested, len(rep.Failed))
	for _, f := range rep.Failed {
		fmt.Printf("  failing %s: %s\n", f.Model, f.Error)
	}
	for name, models := range rep.Changed {
		fmt.Printf("combo %s -> %d models: %s\n", name, len(models), strings.Join(models, ", "))
	}
	for _, name := range rep.Empty {
		fmt.Printf("combo %s left unchanged: none of its models works\n", name)
	}
	return err
}

func banner(s *app.Server, cfg *config.Config) {
	e := os.Stderr
	scheme := "http"
	if cfg.TLSCert != "" {
		scheme = "https"
	}
	fmt.Fprintf(e, "\n9routermcp %s\n  MCP:     %s://%s/mcp\n", version, scheme, s.Addr())
	if a := s.UIAddr(); a != "" {
		fmt.Fprintf(e, "  UI:      http://%s/  (log in with the MCP token)\n", a)
	}
	fmt.Fprintf(e, "  9router: %s\n", cfg.RouterURL)
	fmt.Fprintf(e, "  write:   %v   update: %v\n", cfg.AllowWrite, cfg.AllowUpdate)
	if s.TokenNew {
		fmt.Fprintf(e, "  token:   %s  (generated for this run; set NINEROUTERMCP_TOKEN to keep one)\n", s.Token)
	}
	fmt.Fprintln(e)
}
