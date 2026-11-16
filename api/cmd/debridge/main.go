package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	alldebrid "github.com/pierre-emmanuelJ/open-alldebrid/sdks/go"

	"github.com/baptistecdr/debridge/internal/aria2"
	"github.com/baptistecdr/debridge/internal/auth"
	"github.com/baptistecdr/debridge/internal/config"
	"github.com/baptistecdr/debridge/internal/engine"
	"github.com/baptistecdr/debridge/internal/metrics"
	"github.com/baptistecdr/debridge/internal/server"
	"github.com/baptistecdr/debridge/internal/store"
	"github.com/baptistecdr/debridge/internal/web"
)

// version is set at build time (-ldflags "-X main.version=X.Y.Z", see the Dockerfile).
var version = "dev"

func main() {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	// Any argument is a command: never start a second server by mistake.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			if err := healthcheck(context.Background()); err != nil {
				log.Error("unhealthy", "err", err)
				os.Exit(1)
			}
			return
		default:
			log.Error("unknown command (the only one is healthcheck)", "command", os.Args[1])
			os.Exit(2)
		}
	}
	if err := run(log); err != nil {
		log.Error("fatal", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Error("close database", "err", err)
		}
	}()

	var authn auth.Authenticator = auth.None{}
	if cfg.AuthMode == config.AuthCloudflare {
		authn, err = auth.NewCloudflare(
			"https://"+cfg.CFTeamDomain+"/cdn-cgi/access/certs",
			"https://"+cfg.CFTeamDomain,
			cfg.CFAudience)
		if err != nil {
			return err
		}
	} else {
		log.Warn("authentication is DISABLED (DEBRIDGE_AUTH_MODE=none): never expose this instance")
	}

	m := metrics.New()
	ad := alldebrid.New(cfg.AllDebridKey, alldebrid.WithBaseURL(cfg.AllDebridBaseURL), alldebrid.WithUserAgent("debridge"))
	eng := engine.New(st, engine.NewDebrid(ad), aria2.New(cfg.Aria2URL, cfg.Aria2Secret), &engine.Settings{
		PollInterval:    cfg.PollInterval,
		RetryBaseDelay:  cfg.RetryBaseDelay,
		MaxRetries:      cfg.MaxRetries,
		Workers:         cfg.Workers,
		DownloadDir:     cfg.Aria2Dir,
		Exclude:         cfg.ExcludePatterns,
		RetentionDays:   cfg.RetentionDays,
		PendingTimeout:  cfg.PendingTimeout,
		CleanupInterval: cfg.CleanupInterval,
		Metrics:         m,
	}, log)
	m.Register(metrics.Gauges{Version: version, Workers: cfg.Workers, Busy: eng.Busy, Paused: eng.Paused, Store: st})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	engineDone := make(chan struct{})
	go func() { eng.Run(ctx); close(engineDone) }()

	info := server.Info{Version: version, MaxRetries: cfg.MaxRetries, RetentionDays: cfg.RetentionDays, PollSeconds: int(cfg.PollInterval.Seconds())}
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.New(st, eng, authn, info, m, web.Handler(), log),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute, // uploads of up to 64 MB
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	serveErr := make(chan error, 2)
	go func() {
		log.Info("listening", "version", version, "addr", cfg.Listen, "auth", cfg.AuthMode, "workers", cfg.Workers, "exclude", cfg.ExcludePatterns)
		serveErr <- srv.ListenAndServe()
	}()
	// The metrics get a listener of their own: unauthenticated, for a scraper
	// on the host or the Docker network, never published through the proxy.
	var metricsSrv *http.Server
	if cfg.MetricsListen != "" {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", m.Handler())
		metricsSrv = &http.Server{
			Addr:              cfg.MetricsListen,
			Handler:           mux,
			ReadHeaderTimeout: 10 * time.Second,
			WriteTimeout:      30 * time.Second,
			MaxHeaderBytes:    16 << 10,
		}
		go func() {
			log.Info("serving metrics", "addr", cfg.MetricsListen)
			serveErr <- metricsSrv.ListenAndServe()
		}()
	}

	select {
	case err := <-serveErr:
		stop()
		<-engineDone
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	case <-ctx.Done():
	}
	log.Info("shutting down")
	// ctx is already cancelled; the shutdown needs its own deadline.
	shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		log.Error("http shutdown", "err", err)
	}
	if metricsSrv != nil {
		_ = metricsSrv.Shutdown(shutdown)
	}
	<-engineDone // workers finish their current step before the database closes
	return nil
}
