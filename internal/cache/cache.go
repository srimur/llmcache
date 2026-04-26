// Package cache implements a SQLite-backed response cache + event log.
//
// Tables:
//   entries — one row per cached response, keyed by hash
//   events  — append-only log of hits/misses/stores, used for stats
package cache

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	_ "modernc.org/sqlite"
)

// Entry is a single cached response.
type Entry struct {
	Key          string
	Provider     string // "anthropic" | "openai"
	Model        string
	Endpoint     string // e.g. "/v1/messages"
	StatusCode   int
	Headers      []byte // JSON-encoded http.Header (filtered)
	Body         []byte // raw response body, non-streaming form
	InputTokens  int
	OutputTokens int
	CreatedAt    time.Time
	HitCount     int
}

// Event records a single proxy event for stats.
type Event struct {
	Time      time.Time
	Kind      string // "hit" | "miss" | "store"
	Key       string
	Provider  string
	Model     string
	InputTok  int
	OutputTok int
	LatencyMs int
}

// Stats is a denormalized snapshot for the /__stats endpoint.
type Stats struct {
	TotalEntries     int                      `json:"total_entries"`
	TotalHits        int                      `json:"total_hits"`
	TotalMisses      int                      `json:"total_misses"`
	HitRate          float64                  `json:"hit_rate"`
	HitsByModel      map[string]int           `json:"hits_by_model"`
	TokensSavedByMdl map[string]TokensByModel `json:"tokens_saved_by_model"`
}

// TokensByModel breaks tokens down by direction so we can price properly.
type TokensByModel struct {
	Input  int `json:"input"`
	Output int `json:"output"`
}

// Cache is the storage handle.
type Cache struct {
	db *sql.DB
}

// ErrMiss is returned by Get when no entry exists for a key.
var ErrMiss = errors.New("cache miss")

// Open returns a Cache backed by SQLite at path. Use ":memory:" for tests.
func Open(path string) (*Cache, error) {
	dsn := fmt.Sprintf("%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	// :memory: gives each pooled connection its own private database, so a
	// table created on one connection is invisible to the next. Pin the pool
	// to a single connection in that case.
	if path == ":memory:" {
		db.SetMaxOpenConns(1)
	}
	c := &Cache{db: db}
	if err := c.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return c, nil
}

// Close closes the underlying database.
func (c *Cache) Close() error { return c.db.Close() }

func (c *Cache) migrate() error {
	const schema = `
CREATE TABLE IF NOT EXISTS entries (
    key            TEXT PRIMARY KEY,
    provider       TEXT NOT NULL,
    model          TEXT NOT NULL,
    endpoint       TEXT NOT NULL,
    status_code    INTEGER NOT NULL,
    headers        BLOB NOT NULL,
    body           BLOB NOT NULL,
    input_tokens   INTEGER NOT NULL DEFAULT 0,
    output_tokens  INTEGER NOT NULL DEFAULT 0,
    created_at     INTEGER NOT NULL,
    hit_count      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_entries_created  ON entries(created_at);
CREATE INDEX IF NOT EXISTS idx_entries_provider ON entries(provider, model);

CREATE TABLE IF NOT EXISTS events (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    ts          INTEGER NOT NULL,
    kind        TEXT NOT NULL,
    key         TEXT NOT NULL,
    provider    TEXT NOT NULL,
    model       TEXT NOT NULL,
    input_tok   INTEGER NOT NULL DEFAULT 0,
    output_tok  INTEGER NOT NULL DEFAULT 0,
    latency_ms  INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_events_ts ON events(ts);
`
	if _, err := c.db.Exec(schema); err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	return nil
}

// Get fetches an entry by key. Increments hit_count on success.
func (c *Cache) Get(key string) (*Entry, error) {
	row := c.db.QueryRow(`
SELECT key, provider, model, endpoint, status_code, headers, body,
       input_tokens, output_tokens, created_at, hit_count
FROM entries WHERE key = ?`, key)

	var e Entry
	var createdUnix int64
	if err := row.Scan(
		&e.Key, &e.Provider, &e.Model, &e.Endpoint, &e.StatusCode,
		&e.Headers, &e.Body, &e.InputTokens, &e.OutputTokens,
		&createdUnix, &e.HitCount,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrMiss
		}
		return nil, fmt.Errorf("get: %w", err)
	}
	e.CreatedAt = time.Unix(createdUnix, 0)

	// Bump hit count. Best-effort; reflect the new value in the returned entry.
	if _, err := c.db.Exec(`UPDATE entries SET hit_count = hit_count + 1 WHERE key = ?`, key); err == nil {
		e.HitCount++
	}
	return &e, nil
}

// Put stores an entry, replacing any existing row with the same key.
func (c *Cache) Put(e *Entry) error {
	if e.CreatedAt.IsZero() {
		e.CreatedAt = time.Now()
	}
	_, err := c.db.Exec(`
INSERT INTO entries
  (key, provider, model, endpoint, status_code, headers, body,
   input_tokens, output_tokens, created_at, hit_count)
VALUES (?,?,?,?,?,?,?,?,?,?,0)
ON CONFLICT(key) DO UPDATE SET
  provider     = excluded.provider,
  model        = excluded.model,
  endpoint     = excluded.endpoint,
  status_code  = excluded.status_code,
  headers      = excluded.headers,
  body         = excluded.body,
  input_tokens = excluded.input_tokens,
  output_tokens= excluded.output_tokens,
  created_at   = excluded.created_at`,
		e.Key, e.Provider, e.Model, e.Endpoint, e.StatusCode,
		e.Headers, e.Body, e.InputTokens, e.OutputTokens, e.CreatedAt.Unix(),
	)
	if err != nil {
		return fmt.Errorf("put: %w", err)
	}
	return nil
}

// LogEvent records an event. Intended to be called in a goroutine off the
// hot path — failures are returned but typically logged and discarded.
func (c *Cache) LogEvent(e Event) error {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	_, err := c.db.Exec(`
INSERT INTO events (ts, kind, key, provider, model, input_tok, output_tok, latency_ms)
VALUES (?,?,?,?,?,?,?,?)`,
		e.Time.Unix(), e.Kind, e.Key, e.Provider, e.Model,
		e.InputTok, e.OutputTok, e.LatencyMs,
	)
	if err != nil {
		return fmt.Errorf("log event: %w", err)
	}
	return nil
}

// Snapshot computes current stats.
func (c *Cache) Snapshot() (*Stats, error) {
	s := &Stats{
		HitsByModel:      map[string]int{},
		TokensSavedByMdl: map[string]TokensByModel{},
	}
	if err := c.db.QueryRow(`SELECT COUNT(*) FROM entries`).Scan(&s.TotalEntries); err != nil {
		return nil, err
	}

	rows, err := c.db.Query(`
SELECT kind, model, COUNT(*), COALESCE(SUM(input_tok),0), COALESCE(SUM(output_tok),0)
FROM events
GROUP BY kind, model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	for rows.Next() {
		var kind, model string
		var count, in, out int
		if err := rows.Scan(&kind, &model, &count, &in, &out); err != nil {
			return nil, err
		}
		switch kind {
		case "hit":
			s.TotalHits += count
			s.HitsByModel[model] += count
			tb := s.TokensSavedByMdl[model]
			tb.Input += in
			tb.Output += out
			s.TokensSavedByMdl[model] = tb
		case "miss":
			s.TotalMisses += count
		}
	}
	if total := s.TotalHits + s.TotalMisses; total > 0 {
		s.HitRate = float64(s.TotalHits) / float64(total)
	}
	return s, nil
}
