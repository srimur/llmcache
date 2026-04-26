// Package upstream contains provider-specific helpers for parsing
// requests and responses. Each provider has subtle differences in
// where the model and token counts live in the JSON.
package upstream

import (
	"encoding/json"
	"strings"
)

// Provider identifies the upstream service.
type Provider string

const (
	Anthropic Provider = "anthropic"
	OpenAI    Provider = "openai"
)

// DetectFromHost picks a provider given the upstream host the proxy is
// configured for. Empty result means "unknown / passthrough".
func DetectFromHost(host string) Provider {
	h := strings.ToLower(host)
	switch {
	case strings.Contains(h, "anthropic.com"):
		return Anthropic
	case strings.Contains(h, "openai.com"), strings.Contains(h, "openai.azure.com"):
		return OpenAI
	}
	return ""
}

// RequestMeta is the bits we extract from a request body for caching/stats.
type RequestMeta struct {
	Model    string
	Stream   bool // client asked for a stream
}

// ParseRequest pulls model + stream flag from a request body. Returns
// zero values if fields are missing — callers must treat empty model
// as "unknown" rather than failing.
func ParseRequest(body []byte) RequestMeta {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return RequestMeta{}
	}
	m := RequestMeta{}
	if v, ok := raw["model"].(string); ok {
		m.Model = v
	}
	if v, ok := raw["stream"].(bool); ok {
		m.Stream = v
	}
	return m
}

// ResponseMeta is the bits we extract from a (non-streaming) response body
// for accounting purposes.
type ResponseMeta struct {
	Model        string
	InputTokens  int
	OutputTokens int
}

// ParseResponse extracts token usage from a non-streaming JSON response.
// Anthropic shape: {"model":..., "usage":{"input_tokens":N,"output_tokens":N}}
// OpenAI    shape: {"model":..., "usage":{"prompt_tokens":N,"completion_tokens":N}}
// Falls back to zeros if the shape is unrecognized.
func ParseResponse(body []byte, p Provider) ResponseMeta {
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		return ResponseMeta{}
	}
	m := ResponseMeta{}
	if v, ok := raw["model"].(string); ok {
		m.Model = v
	}
	usage, _ := raw["usage"].(map[string]any)
	if usage == nil {
		return m
	}
	switch p {
	case Anthropic:
		m.InputTokens = intFromAny(usage["input_tokens"])
		m.OutputTokens = intFromAny(usage["output_tokens"])
	case OpenAI:
		m.InputTokens = intFromAny(usage["prompt_tokens"])
		m.OutputTokens = intFromAny(usage["completion_tokens"])
	default:
		// Try both shapes; whichever has values wins.
		m.InputTokens = firstNonZero(intFromAny(usage["input_tokens"]), intFromAny(usage["prompt_tokens"]))
		m.OutputTokens = firstNonZero(intFromAny(usage["output_tokens"]), intFromAny(usage["completion_tokens"]))
	}
	return m
}

func intFromAny(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	}
	return 0
}

func firstNonZero(vals ...int) int {
	for _, v := range vals {
		if v != 0 {
			return v
		}
	}
	return 0
}
