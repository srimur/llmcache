package proxy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/srimur/llmcache/internal/cache"
)

// fakeAnthropic returns canned Anthropic-shaped responses and counts hits.
func fakeAnthropic(t *testing.T) (*httptest.Server, *int) {
	t.Helper()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
  "id":"msg_test",
  "type":"message",
  "role":"assistant",
  "model":"claude-opus-4-7",
  "content":[{"type":"text","text":"hi"}],
  "usage":{"input_tokens":10,"output_tokens":2}
}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func newServer(t *testing.T, upstream string, mode Mode) (*Server, *cache.Cache) {
	t.Helper()
	c, err := cache.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	// Override host detection by passing the live test URL — we still
	// want anthropic-shape parsing, so cheat: pass a URL where the host
	// CONTAINS "anthropic.com" via a header? No — we just rely on the
	// fact that the test server doesn't have anthropic.com in its host,
	// which means we'll fall back to "unknown" provider mode. The
	// upstream parser handles unknown by trying both shapes, so token
	// counts still work.
	s, err := New(Config{UpstreamBase: upstream, Mode: mode}, c)
	if err != nil {
		t.Fatal(err)
	}
	return s, c
}

func TestRecord_FirstMissThenHit(t *testing.T) {
	up, upHits := fakeAnthropic(t)
	s, c := newServer(t, up.URL, ModeRecord)

	body := []byte(`{"model":"claude-opus-4-7","messages":[{"role":"user","content":"hi"}]}`)
	doReq := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}

	// First call -> upstream
	w1 := doReq()
	if w1.Code != http.StatusOK {
		t.Fatalf("first: status %d, body=%s", w1.Code, w1.Body.String())
	}
	if *upHits != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", *upHits)
	}

	// Second call -> cache (event log is async, give it a moment by
	// querying cache directly)
	w2 := doReq()
	if w2.Code != http.StatusOK {
		t.Fatalf("second: status %d", w2.Code)
	}
	if *upHits != 1 {
		t.Errorf("expected upstream still 1, got %d (cache miss?)", *upHits)
	}
	if got := w2.Header().Get("X-LLMCache"); got != "hit" {
		t.Errorf("expected X-LLMCache=hit on cached response, got %q", got)
	}

	// Sanity: responses should match
	if w1.Body.String() != w2.Body.String() {
		t.Errorf("body mismatch:\n  miss: %s\n  hit:  %s", w1.Body.String(), w2.Body.String())
	}

	// Verify token counts were extracted (provider is "unknown" but parser
	// still tries both shapes).
	// We can introspect via Snapshot, after giving the async logger a tick.
	for i := 0; i < 50; i++ {
		snap, _ := c.Snapshot()
		if snap.TotalHits == 1 && snap.TotalMisses == 1 {
			return
		}
	}
	t.Errorf("expected 1 hit and 1 miss in event log; got snapshot")
}

func TestReplay_MissReturns502(t *testing.T) {
	up, upHits := fakeAnthropic(t)
	s, _ := newServer(t, up.URL, ModeReplay)

	body := []byte(`{"model":"x","messages":[]}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)

	if w.Code != http.StatusBadGateway {
		t.Errorf("expected 502 in replay+miss, got %d body=%s", w.Code, w.Body.String())
	}
	if *upHits != 0 {
		t.Errorf("expected NO upstream calls in replay mode, got %d", *upHits)
	}
}

func TestStreamingClient_GetsSyntheticStream(t *testing.T) {
	up, _ := fakeAnthropic(t)
	s, _ := newServer(t, up.URL, ModeRecord)

	body := []byte(`{"model":"claude-opus-4-7","messages":[{"role":"user","content":"hi"}],"stream":true}`)
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)

	if got := w.Header().Get("Content-Type"); got != "text/event-stream" {
		t.Errorf("expected text/event-stream, got %q", got)
	}
	if !strings.HasPrefix(w.Body.String(), "data: ") {
		t.Errorf("expected SSE 'data: ' prefix, got: %s", w.Body.String())
	}
	// Body should embed the upstream JSON.
	if !strings.Contains(w.Body.String(), `"model":"claude-opus-4-7"`) {
		t.Errorf("expected upstream JSON in SSE body, got: %s", w.Body.String())
	}
}

func TestPassthrough_NonCachedPath(t *testing.T) {
	hits := 0
	upsrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer upsrv.Close()

	s, _ := newServer(t, upsrv.URL, ModeRecord)

	// GET to a non-chat path should pass straight through.
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("status: %d", w.Code)
	}
	if hits != 1 {
		t.Errorf("expected 1 upstream hit, got %d", hits)
	}

	// Same again — should NOT be cached, so still hits upstream.
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	s.ServeHTTP(w2, req2)
	if hits != 2 {
		t.Errorf("expected 2 upstream hits (no caching of GET), got %d", hits)
	}
}

func TestStripStreamField(t *testing.T) {
	in := []byte(`{"model":"x","messages":[],"stream":true,"stream_options":{"include_usage":true}}`)
	out := stripStreamField(in)
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["stream"]; ok {
		t.Errorf("expected 'stream' to be removed")
	}
	if _, ok := m["stream_options"]; ok {
		t.Errorf("expected 'stream_options' to be removed")
	}
	if m["model"] != "x" {
		t.Errorf("expected model preserved")
	}
}
