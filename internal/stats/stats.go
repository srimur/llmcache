// Package stats serves /__stats (JSON) and /__dashboard (HTML).
//
// The HTML view is intentionally one file, no JS frameworks. It reads
// the JSON via fetch() and renders. Goal: someone takes a screenshot
// of "$847 saved this week" and posts it. Optimize for that.
package stats

import (
	_ "embed"
	"encoding/json"
	"net/http"

	"github.com/srimur/llmcache/internal/cache"
	"github.com/srimur/llmcache/internal/config"
)

//go:embed dashboard.html
var dashboardHTML []byte

// Handler returns an http.Handler that serves /__stats and /__dashboard.
func Handler(c *cache.Cache, p config.Pricing) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/__stats", func(w http.ResponseWriter, r *http.Request) {
		snap, err := c.Snapshot()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		// Decorate with $ saved per model.
		type modelStat struct {
			Model        string  `json:"model"`
			Hits         int     `json:"hits"`
			InputTokens  int     `json:"input_tokens"`
			OutputTokens int     `json:"output_tokens"`
			USDSaved     float64 `json:"usd_saved"`
		}
		var perModel []modelStat
		var totalUSD float64
		for model, hits := range snap.HitsByModel {
			tb := snap.TokensSavedByMdl[model]
			usd := p.Price(model, tb.Input, tb.Output)
			totalUSD += usd
			perModel = append(perModel, modelStat{
				Model: model, Hits: hits,
				InputTokens: tb.Input, OutputTokens: tb.Output,
				USDSaved: usd,
			})
		}

		out := map[string]any{
			"total_entries":    snap.TotalEntries,
			"total_hits":       snap.TotalHits,
			"total_misses":     snap.TotalMisses,
			"hit_rate":         snap.HitRate,
			"total_usd_saved":  totalUSD,
			"by_model":         perModel,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})

	mux.HandleFunc("/__dashboard", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(dashboardHTML)
	})

	return mux
}
