package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"time"
)

var version = "dev" // set with -ldflags at build time

const browserTimeout = 10 * time.Second

func main() {
	if err := run(); err != nil {
		slog.Error("subway failed", "error", err)
		os.Exit(1)
	}
}

func run() error {
	configPath := flag.String("config", "", "path to the config file (default ~/.config/subway/config.yaml)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if flag.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", flag.Arg(0))
	}
	if *showVersion {
		fmt.Println("subway", version)
		return nil
	}

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	cfg, err := loadConfig(*configPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	ln, err := listen(cfg.Address)
	if err != nil {
		return err
	}
	slog.Info("listening", "version", version, "address", cfg.Address, "control_socket", cfg.ControlSocket)

	s := &server{browse: openBrowser}
	if cfg.ControlSocket != "" {
		s.forwards = newForwarder(cfg)
	}
	return s.serve(ctx, ln)
}

// openBrowser leaves the output of open out of its error because that output
// can contain the full URL, and errors are logged.
func openBrowser(ctx context.Context, rawURL string) error {
	ctx, cancel := context.WithTimeout(ctx, browserTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "open", rawURL)
	cmd.WaitDelay = waitDelay
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("open browser: %w", errors.Join(err, ctx.Err()))
	}
	return nil
}
