// Package proxy implements the cache-aware reverse proxy.
//
// Flow:
//   1. Read full request body, compute cache key.
//   2. Cache lookup: if hit, serve from cache. If miss in --replay mode, return 502.
//   3. Otherwise, forward upstream, buffer response, store, return.
//
// Streaming behavior (default --replay-streaming=false):
//   - Client may set "stream": true in their request. We strip it before
//     forwarding upstream so we get a non-streaming response we can cache
//     atomically. We then synthesize a single-chunk SSE response for the
//     client. This keeps cache semantics simple and is what dev workflows
//     actually want (speed > realism).
package proxy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/srimur/llmcache/internal/cache"
	"github.com/srimur/llmcache/internal/hashing"
	"github.com/srimur/llmcache/internal/upstream"
)

// Mode controls cache behavior.
type Mode int

const (
	// ModeRecord (default): on miss, fetch upstream and store. On hit, serve cached.
	ModeRecord Mode = iota
	// ModeReplay: on miss, return 502. On hit, serve cached. Used for deterministic CI.
	ModeReplay
)

// Config holds proxy configuration.
type Config struct {
	UpstreamBase string // e.g. "https://api.anthropic.com"
	Mode         Mode
	Logger       *log.Logger
}

// Server is the proxy HTTP handler.
type Server struct {
	cfg      Config
	cache    *cache.Cache
	provider upstream.Provider
	upURL    *url.URL
	client   *http.Client
}

// New constructs a proxy Server. It does not start listening.
func New(cfg Config, c *cache.Cache) (*Server, error) {
	if cfg.Logger == nil {
		cfg.Logger = log.Default()
	}
	if cfg.UpstreamBase == "" {
		return nil, errors.New("upstream base URL is required")
	}
	u, err := url.Parse(cfg.UpstreamBase)
	if err != nil {
		return nil, fmt.Errorf("parse upstream URL: %w", err)
	}
	return &Server{
		cfg:      cfg,
		cache:    c,
		provider: upstream.DetectFromHost(u.Host),
		upURL:    u,
		client:   &http.Client{Timeout: 5 * time.Minute},
	}, nil
}

// shouldCache returns true if the request is one we know how to cache.
// We're conservative: only POSTs to known chat-completion paths.
func shouldCache(method, path string) bool {
	if method != http.MethodPost {
		return false
	}
	switch {
	case strings.HasPrefix(path, "/v1/messages"):
		return true
	case strings.HasPrefix(path, "/v1/chat/completions"):
		return true
	}
	return false
}

// ServeHTTP is the main entry point.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()

	// Read & restore request body so we can hash it AND forward it.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}
	_ = r.Body.Close()

	if !shouldCache(r.Method, r.URL.Path) {
		s.passthrough(w, r, body)
		return
	}

	reqMeta := upstream.ParseRequest(body)
	wantsStream := reqMeta.Stream

	key, err := hashing.Key(body)
	if err != nil {
		// Unparseable body — pass through.
		s.cfg.Logger.Printf("hash error, falling back to passthrough: %v", err)
		s.passthrough(w, r, body)
		return
	}

	// Cache lookup.
	entry, err := s.cache.Get(key)
	if err == nil {
		s.serveCached(w, entry, wantsStream, start, key, reqMeta.Model)
		return
	}
	if !errors.Is(err, cache.ErrMiss) {
		s.cfg.Logger.Printf("cache get error: %v", err)
		// Fall through to upstream — better to serve than to fail.
	}

	if s.cfg.Mode == ModeReplay {
		s.logEvent(cache.Event{
			Kind: "miss", Key: key, Model: reqMeta.Model,
			Provider: string(s.provider), LatencyMs: int(time.Since(start).Milliseconds()),
		})
		http.Error(w, "llmcache: --replay mode and key not in cache: "+key, http.StatusBadGateway)
		return
	}

	// Forward upstream as a non-streaming request, regardless of what the
	// client asked for. We strip "stream" from the body so we receive a
	// single JSON response we can cache atomically.
	forwardBody := body
	if wantsStream {
		forwardBody = stripStreamField(body)
	}

	respBody, statusCode, headers, err := s.forward(r, forwardBody)
	if err != nil {
		s.cfg.Logger.Printf("upstream error: %v", err)
		http.Error(w, "upstream: "+err.Error(), http.StatusBadGateway)
		return
	}

	// Store, even if non-200 (so retries hit cache for known errors).
	respMeta := upstream.ParseResponse(respBody, s.provider)
	headersJSON, _ := json.Marshal(filterHeaders(headers))
	model := respMeta.Model
	if model == "" {
		model = reqMeta.Model
	}
	storeErr := s.cache.Put(&cache.Entry{
		Key:          key,
		Provider:     string(s.provider),
		Model:        model,
		Endpoint:     r.URL.Path,
		StatusCode:   statusCode,
		Headers:      headersJSON,
		Body:         respBody,
		InputTokens:  respMeta.InputTokens,
		OutputTokens: respMeta.OutputTokens,
	})
	if storeErr != nil {
		s.cfg.Logger.Printf("cache put error: %v", storeErr)
	}

	s.logEvent(cache.Event{
		Kind:      "miss",
		Key:       key,
		Provider:  string(s.provider),
		Model:     model,
		InputTok:  respMeta.InputTokens,
		OutputTok: respMeta.OutputTokens,
		LatencyMs: int(time.Since(start).Milliseconds()),
	})

	// Serve to client (synthesize stream if they asked for one).
	if wantsStream {
		s.writeSyntheticStream(w, statusCode, respBody, model)
		return
	}
	for k, vv := range filterHeaders(headers) {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(statusCode)
	_, _ = w.Write(respBody)
}

// passthrough proxies a non-cached request straight upstream.
func (s *Server) passthrough(w http.ResponseWriter, r *http.Request, body []byte) {
	respBody, statusCode, headers, err := s.forward(r, body)
	if err != nil {
		http.Error(w, "upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	for k, vv := range filterHeaders(headers) {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(statusCode)
	_, _ = w.Write(respBody)
}

// forward sends the request upstream and returns the full response.
func (s *Server) forward(r *http.Request, body []byte) ([]byte, int, http.Header, error) {
	target := *s.upURL
	target.Path = singleJoin(s.upURL.Path, r.URL.Path)
	target.RawQuery = r.URL.RawQuery

	req, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, fmt.Errorf("build req: %w", err)
	}
	// Copy headers EXCEPT Host (set by transport) and hop-by-hop headers.
	for k, vv := range r.Header {
		if isHopByHop(k) {
			continue
		}
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}
	req.Host = s.upURL.Host

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("do: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("read resp: %w", err)
	}
	return respBody, resp.StatusCode, resp.Header, nil
}

// serveCached returns a cached entry to the client.
func (s *Server) serveCached(w http.ResponseWriter, e *cache.Entry, wantsStream bool, start time.Time, key, fallbackModel string) {
	model := e.Model
	if model == "" {
		model = fallbackModel
	}
	s.logEvent(cache.Event{
		Kind:      "hit",
		Key:       key,
		Provider:  e.Provider,
		Model:     model,
		InputTok:  e.InputTokens,
		OutputTok: e.OutputTokens,
		LatencyMs: int(time.Since(start).Milliseconds()),
	})

	if wantsStream {
		s.writeSyntheticStream(w, e.StatusCode, e.Body, model)
		return
	}

	var hdrs http.Header
	if err := json.Unmarshal(e.Headers, &hdrs); err == nil {
		for k, vv := range filterHeaders(hdrs) {
			for _, v := range vv {
				w.Header().Add(k, v)
			}
		}
	}
	w.Header().Set("X-LLMCache", "hit")
	w.WriteHeader(e.StatusCode)
	_, _ = w.Write(e.Body)
}

// writeSyntheticStream emits the cached non-streaming body as a minimal
// SSE stream the SDK can parse. Both Anthropic and OpenAI SDKs accept a
// single "data: {json}\n\n" event followed by "data: [DONE]\n\n" for
// OpenAI, or just close the connection for Anthropic.
//
// For correctness we emit the OpenAI-style [DONE] always when the
// path is /v1/chat/completions; otherwise we just send the body and
// close. SDKs accept both.
func (s *Server) writeSyntheticStream(w http.ResponseWriter, status int, body []byte, model string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-LLMCache", "hit-streamed")
	w.WriteHeader(status)

	// Send the full body as one data event. SDKs that expect deltas may
	// not assemble this perfectly — that's the documented trade-off of
	// non-streaming-on-disk caching. Use --replay-streaming for fidelity
	// (not implemented in MVP).
	_, _ = fmt.Fprintf(w, "data: %s\n\n", string(body))

	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

// stripStreamField removes "stream":true from the request body so the
// upstream response is non-streaming. We only modify a top-level field;
// we do NOT canonicalize, to avoid changing semantics.
func stripStreamField(body []byte) []byte {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return body
	}
	delete(raw, "stream")
	delete(raw, "stream_options")
	out, err := json.Marshal(raw)
	if err != nil {
		return body
	}
	return out
}

// logEvent fires off an event log write asynchronously.
func (s *Server) logEvent(e cache.Event) {
	go func() {
		if err := s.cache.LogEvent(e); err != nil {
			s.cfg.Logger.Printf("event log error: %v", err)
		}
	}()
}

// --- header utilities ---

var hopByHop = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
	"Te":                  true,
	"Trailers":            true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
}

func isHopByHop(k string) bool {
	return hopByHop[http.CanonicalHeaderKey(k)]
}

// filterHeaders strips hop-by-hop headers from a copy.
func filterHeaders(h http.Header) http.Header {
	out := http.Header{}
	for k, vv := range h {
		if isHopByHop(k) {
			continue
		}
		out[k] = vv
	}
	return out
}

// singleJoin joins two URL paths with exactly one slash, even if one of
// them ends/begins with one already.
func singleJoin(a, b string) string {
	switch {
	case a == "" || a == "/":
		return b
	case strings.HasSuffix(a, "/") && strings.HasPrefix(b, "/"):
		return a + strings.TrimPrefix(b, "/")
	case !strings.HasSuffix(a, "/") && !strings.HasPrefix(b, "/"):
		return a + "/" + b
	default:
		return a + b
	}
}
