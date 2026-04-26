// llmcache: a local caching proxy for LLM APIs.
//
// Usage:
//   llmcache --upstream https://api.anthropic.com
//   ANTHROPIC_BASE_URL=http://localhost:11434 your-app
//
// Flags:
//   --upstream URL       upstream API base (required)
//   --addr HOST:PORT     listen address (default 127.0.0.1:11434)
//   --db PATH            SQLite cache path (default $HOME/.llmcache/cache.db)
//   --replay             cache-only mode; miss returns 502
//   --allow-remote       allow binding to non-localhost addresses
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/srimur/llmcache/internal/cache"
	"github.com/srimur/llmcache/internal/config"
	"github.com/srimur/llmcache/internal/proxy"
	"github.com/srimur/llmcache/internal/stats"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "llmcache:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		upstream    = flag.String("upstream", "", "upstream API base URL (required), e.g. https://api.anthropic.com")
		addr        = flag.String("addr", "127.0.0.1:11434", "listen address")
		dbPath      = flag.String("db", "", "SQLite cache path (default: $HOME/.llmcache/cache.db)")
		replay      = flag.Bool("replay", false, "replay-only mode: cache miss returns 502 (no upstream calls)")
		allowRemote = flag.Bool("allow-remote", false, "allow binding to non-localhost addresses")
		quiet       = flag.Bool("quiet", false, "suppress per-request logs")
	)
	flag.Parse()

	if *upstream == "" {
		flag.Usage()
		return errors.New("--upstream is required")
	}

	// Safety: refuse to bind to non-localhost without explicit consent.
	host := strings.SplitN(*addr, ":", 2)[0]
	if !*allowRemote && host != "" && host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return fmt.Errorf("refusing to bind %s without --allow-remote (no auth, no TLS)", *addr)
	}

	// Resolve cache DB path.
	dbFile := *dbPath
	if dbFile == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return fmt.Errorf("user home: %w", err)
		}
		dbFile = filepath.Join(home, ".llmcache", "cache.db")
	}
	if err := os.MkdirAll(filepath.Dir(dbFile), 0o755); err != nil {
		return fmt.Errorf("mkdir cache dir: %w", err)
	}

	c, err := cache.Open(dbFile)
	if err != nil {
		return fmt.Errorf("open cache: %w", err)
	}
	defer c.Close()

	pricing, err := config.LoadPricing(filepath.Dir(dbFile))
	if err != nil {
		return fmt.Errorf("load pricing: %w", err)
	}

	mode := proxy.ModeRecord
	if *replay {
		mode = proxy.ModeReplay
	}

	logger := log.New(os.Stderr, "llmcache ", log.LstdFlags|log.Lmsgprefix)
	if *quiet {
		logger = log.New(os.Stderr, "", 0)
	}

	srv, err := proxy.New(proxy.Config{
		UpstreamBase: *upstream,
		Mode:         mode,
		Logger:       logger,
	}, c)
	if err != nil {
		return fmt.Errorf("init proxy: %w", err)
	}

	// Compose: stats endpoints first (so /__stats wins), proxy as fallback.
	statsHandler := stats.Handler(c, pricing)
	mux := http.NewServeMux()
	mux.Handle("/__stats", statsHandler)
	mux.Handle("/__dashboard", statsHandler)
	mux.Handle("/", srv)

	// Request logging wrapper.
	handler := http.Handler(mux)
	if !*quiet {
		handler = withLogging(mux, logger)
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
	}

	// Banner
	fmt.Fprintf(os.Stderr, "llmcache listening on http://%s -> %s  (mode=%s, db=%s)\n",
		*addr, *upstream, modeName(mode), dbFile)
	fmt.Fprintf(os.Stderr, "dashboard: http://%s/__dashboard\n", *addr)

	// Graceful shutdown
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr, "\nllmcache: shutting down...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

func modeName(m proxy.Mode) string {
	if m == proxy.ModeReplay {
		return "replay"
	}
	return "record"
}

// withLogging wraps a handler with a one-line access log.
func withLogging(h http.Handler, logger *log.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		h.ServeHTTP(rec, r)
		logger.Printf("%s %s -> %d (%s) %s",
			r.Method, r.URL.Path, rec.status, time.Since(start),
			rec.Header().Get("X-LLMCache"))
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}
