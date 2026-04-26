// Package config holds embedded defaults and user-overlay loading.
package config

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

//go:embed pricing.json
var defaultPricingJSON []byte

// ModelPrice is per-million-token pricing in USD.
type ModelPrice struct {
	InputPerMTok  float64 `json:"input"`
	OutputPerMTok float64 `json:"output"`
}

// Pricing maps a model identifier to its price.
type Pricing map[string]ModelPrice

// LoadPricing returns embedded pricing, optionally overlaid with
// $configDir/pricing.json if it exists.
func LoadPricing(configDir string) (Pricing, error) {
	p := Pricing{}
	if err := json.Unmarshal(defaultPricingJSON, &p); err != nil {
		return nil, fmt.Errorf("parse embedded pricing: %w", err)
	}
	if configDir == "" {
		return p, nil
	}
	override := filepath.Join(configDir, "pricing.json")
	b, err := os.ReadFile(override)
	if err != nil {
		if os.IsNotExist(err) {
			return p, nil
		}
		return nil, fmt.Errorf("read %s: %w", override, err)
	}
	var user Pricing
	if err := json.Unmarshal(b, &user); err != nil {
		return nil, fmt.Errorf("parse %s: %w", override, err)
	}
	for k, v := range user {
		p[k] = v
	}
	return p, nil
}

// Price returns the cost in USD for the given model and token counts.
// Returns 0 if the model is unknown.
func (p Pricing) Price(model string, inputTokens, outputTokens int) float64 {
	mp, ok := p[model]
	if !ok {
		return 0
	}
	return (float64(inputTokens)/1_000_000)*mp.InputPerMTok +
		(float64(outputTokens)/1_000_000)*mp.OutputPerMTok
}
