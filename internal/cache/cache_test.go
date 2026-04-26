package cache

import (
	"errors"
	"testing"
)

func newTestCache(t *testing.T) *Cache {
	t.Helper()
	c, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestPutGet_RoundTrip(t *testing.T) {
	c := newTestCache(t)
	e := &Entry{
		Key:          "abc",
		Provider:     "anthropic",
		Model:        "claude-opus-4-7",
		Endpoint:     "/v1/messages",
		StatusCode:   200,
		Headers:      []byte(`{"content-type":["application/json"]}`),
		Body:         []byte(`{"id":"msg_123","content":[{"type":"text","text":"hi"}]}`),
		InputTokens:  10,
		OutputTokens: 5,
	}
	if err := c.Put(e); err != nil {
		t.Fatalf("put: %v", err)
	}

	got, err := c.Get("abc")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if got.Model != e.Model || string(got.Body) != string(e.Body) {
		t.Errorf("round trip mismatch: %+v", got)
	}
	if got.HitCount != 1 {
		t.Errorf("expected hit_count=1 after first Get, got %d", got.HitCount)
	}
}

func TestGet_Miss(t *testing.T) {
	c := newTestCache(t)
	_, err := c.Get("does-not-exist")
	if !errors.Is(err, ErrMiss) {
		t.Errorf("expected ErrMiss, got %v", err)
	}
}

func TestSnapshot_HitRate(t *testing.T) {
	c := newTestCache(t)
	for i := 0; i < 7; i++ {
		_ = c.LogEvent(Event{Kind: "hit", Model: "claude-opus-4-7", InputTok: 100, OutputTok: 50})
	}
	for i := 0; i < 3; i++ {
		_ = c.LogEvent(Event{Kind: "miss", Model: "claude-opus-4-7"})
	}
	s, err := c.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if s.TotalHits != 7 || s.TotalMisses != 3 {
		t.Errorf("hits/misses: got %d/%d, want 7/3", s.TotalHits, s.TotalMisses)
	}
	if s.HitRate < 0.69 || s.HitRate > 0.71 {
		t.Errorf("hit rate: got %.3f, want ~0.700", s.HitRate)
	}
	tb := s.TokensSavedByMdl["claude-opus-4-7"]
	if tb.Input != 700 || tb.Output != 350 {
		t.Errorf("tokens saved: got %+v, want {700, 350}", tb)
	}
}

func TestPut_Overwrite(t *testing.T) {
	c := newTestCache(t)
	_ = c.Put(&Entry{Key: "k", Provider: "x", Model: "m", Endpoint: "/e", StatusCode: 200, Body: []byte("v1"), Headers: []byte("{}")})
	_ = c.Put(&Entry{Key: "k", Provider: "x", Model: "m", Endpoint: "/e", StatusCode: 200, Body: []byte("v2"), Headers: []byte("{}")})
	got, err := c.Get("k")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Body) != "v2" {
		t.Errorf("expected v2 after overwrite, got %s", got.Body)
	}
}
