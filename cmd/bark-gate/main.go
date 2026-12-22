// Command bark-gate is a push gateway in front of bark-server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/d0u9/bark-gate/internal/config"
	"github.com/d0u9/bark-gate/internal/server"
	"github.com/d0u9/bark-gate/internal/upstream"
	"github.com/d0u9/bark-gate/internal/watchdog"
)

// version is set at build time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

// exposedConfig warns about a config file that others can read (spec §7).
const exposedConfig = "the config file holds secrets but group or others can access it; set its mode to 0600"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run is main without process globals, so tests can call it. It returns the
// exit code.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("bark-gate", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "configuration file (required)")
	check := flags.Bool("check", false, "validate the configuration and exit")
	showVersion := flags.Bool("version", false, "print the version and exit")
	if flags.Parse(args) != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, version)
		return 0
	}
	if *path == "" {
		fmt.Fprintln(stderr, "bark-gate: -config is required")
		return 2
	}
	cfg, exposed, err := load(*path)
	if err != nil {
		fmt.Fprintf(stderr, "bark-gate: %v\n", err)
		return 1
	}
	// Placeholder secrets from the docs are public: refuse them for -check and
	// serving alike.
	if items := cfg.Placeholders(); len(items) > 0 {
		for _, item := range items {
			fmt.Fprintf(stderr, "bark-gate: %s: still the example value; replace it with a random secret\n", item)
		}
		return 1
	}
	logger := newLogger(stderr, cfg.LogLevel)
	if exposed {
		logger.Warn(exposedConfig)
	}
	if *check {
		if err := watchdog.CheckStateFile(cfg.StateFile, logger); err != nil {
			fmt.Fprintf(stderr, "bark-gate: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, "configuration ok")
		return 0
	}
	return serve(ctx, cfg, logger)
}

// newLogger is the one place that chooses the log backend: one JSON object
// per line (spec §9), from level up.
func newLogger(w io.Writer, level slog.Level) *slog.Logger {
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level}))
}

// load reads the configuration file and reports whether other users can
// read it.
func load(path string) (cfg *config.Config, exposed bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	cfg, err = config.Load(f)
	return cfg, fi.Mode().Perm()&0o077 != 0, err
}

// serve runs the server and the watchdog until ctx is done or the server
// stops.
func serve(ctx context.Context, cfg *config.Config, logger *slog.Logger) int {
	handler, wd, err := build(cfg, logger, time.Now)
	if err != nil {
		logger.Error("startup failed", "error", err.Error())
		return 1
	}
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		logger.Error("listen failed", "error", err.Error())
		return 1
	}
	srv := server.HTTPServer(handler, cfg.Upstream.Timeout, logger)
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()
	logger.Info("listening", "addr", ln.Addr().String(), "version", version)

	ticker := time.NewTicker(watchdog.Interval(cfg.Heartbeats))
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			wd.Check(ctx, time.Now())
		case err := <-served:
			logger.Error("server stopped", "error", err.Error())
			return 1
		case <-ctx.Done():
			// Long enough for the slowest allowed request: reading it, then
			// waiting for bark-server.
			shutdown, cancel := context.WithTimeout(context.Background(), srv.ReadTimeout+srv.WriteTimeout)
			defer cancel()
			if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
				logger.Error("shutdown failed", "error", err.Error())
				return 1
			}
			logger.Info("stopped")
			return 0
		}
	}
}

// build assembles the HTTP handler and the watchdog from a configuration.
func build(cfg *config.Config, logger *slog.Logger, now func() time.Time) (*server.Server, *watchdog.Watchdog, error) {
	u := cfg.Upstream
	sender := upstream.New(u.URL, u.Timeout, upstream.Options{Prefix: u.Prefix, User: u.User, Password: u.Password})
	wd, err := watchdog.New(cfg.Heartbeats, sender, now(), watchdog.Options{Logger: logger, StateFile: cfg.StateFile})
	if err != nil {
		return nil, nil, err
	}
	return server.New(cfg.Directory, sender, wd, sender, now, server.Options{
		TitlePrefixes: cfg.TitlePrefixes,
		Limits:        cfg.Limits,
		Rates:         cfg.Rates,
		AppRate:       cfg.AppRate,
		Logger:        logger,
	}), wd, nil
}
