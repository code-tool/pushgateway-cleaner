// Command pushgateway-cleaner deletes Pushgateway groups that have not been
// pushed to for a given time.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// basicAuthEnv keeps credentials out of the process arguments and pod spec.
const basicAuthEnv = "PUSHGATEWAY_BASIC_AUTH"

var version = "development"

type config struct {
	baseURL    *url.URL
	expiration time.Duration
	username   string
	password   string
	dryRun     bool
	version    bool
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	cfg, err := parseConfig(args, getenv, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if cfg.version {
		fmt.Fprintln(stdout, version)
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	log := slog.New(slog.NewTextHandler(stdout, nil))
	c := &cleaner{
		baseURL:    cfg.baseURL,
		username:   cfg.username,
		password:   cfg.password,
		expiration: cfg.expiration,
		dryRun:     cfg.dryRun,
		client:     &http.Client{Timeout: 30 * time.Second},
		now:        time.Now,
		log:        log,
	}
	if err := c.clean(ctx); err != nil {
		log.Error("cleanup failed", "error", err)
		return 1
	}
	return 0
}

func parseConfig(args []string, getenv func(string) string, stderr io.Writer) (config, error) {
	var cfg config
	fs := flag.NewFlagSet("pushgateway-cleaner", flag.ContinueOnError)
	fs.SetOutput(stderr)
	metricURL := fs.String("metric-url", "", "Pushgateway metrics `URL`, e.g. http://pushgateway:9091/metrics (required)")
	minutes := fs.Int("expiration-in-minutes", 60, "delete groups last pushed more than this many `minutes` ago")
	auth := fs.String("basic-auth", "", "basic auth `user:password`; prefer the "+basicAuthEnv+" environment variable")
	fs.BoolVar(&cfg.dryRun, "dry-run", false, "only log what would be deleted")
	fs.BoolVar(&cfg.version, "version", false, "print version and exit")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	if cfg.version {
		return cfg, nil
	}
	if fs.NArg() > 0 {
		return cfg, fmt.Errorf("unexpected arguments: %q", fs.Args())
	}

	if *metricURL == "" {
		return cfg, errors.New("--metric-url is required")
	}
	var err error
	if cfg.baseURL, err = parseBaseURL(*metricURL); err != nil {
		return cfg, err
	}

	if *minutes <= 0 {
		return cfg, errors.New("--expiration-in-minutes must be positive")
	}
	cfg.expiration = time.Duration(*minutes) * time.Minute

	if *auth == "" {
		*auth = getenv(basicAuthEnv)
	}
	if *auth != "" {
		var ok bool
		cfg.username, cfg.password, ok = strings.Cut(*auth, ":")
		if !ok || cfg.username == "" || cfg.password == "" {
			return cfg, errors.New("basic auth must have the form user:password")
		}
	}
	return cfg, nil
}

// parseBaseURL strips the /metrics suffix, keeping any route prefix.
func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid --metric-url: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("--metric-url must be an absolute http(s) URL")
	}
	prefix, ok := strings.CutSuffix(strings.TrimRight(u.Path, "/"), "/metrics")
	if !ok {
		return nil, errors.New("--metric-url must end with /metrics")
	}
	u.Path, u.RawPath, u.RawQuery, u.Fragment = prefix, "", "", ""
	return u, nil
}
