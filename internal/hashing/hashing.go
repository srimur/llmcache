// Package hashing computes stable cache keys from request bodies.
//
// Two clients may serialize semantically identical JSON differently
// (key order, whitespace). We canonicalize by recursively sorting object
// keys, drop fields that don't affect the response (e.g. "stream"),
// re-marshal, then SHA256 the result.
package hashing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

// defaultStripFields are JSON fields ignored when hashing. They affect
// transport behavior, not the model's output content.
var defaultStripFields = map[string]bool{
	"stream":         true,
	"stream_options": true,
}

// Key returns a hex-encoded SHA256 of the canonicalized request body.
// extraStrip lets the caller add per-route fields to ignore.
func Key(body []byte, extraStrip ...string) (string, error) {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return "", fmt.Errorf("unmarshal: %w", err)
	}

	strip := make(map[string]bool, len(defaultStripFields)+len(extraStrip))
	for k := range defaultStripFields {
		strip[k] = true
	}
	for _, k := range extraStrip {
		strip[k] = true
	}

	v = canonicalize(v, strip)

	canonical, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal canonical: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func canonicalize(v any, strip map[string]bool) any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			if strip[k] {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)

		out := make(orderedMap, 0, len(keys))
		for _, k := range keys {
			out = append(out, kv{Key: k, Val: canonicalize(x[k], strip)})
		}
		return out

	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = canonicalize(e, strip)
		}
		return out

	default:
		return v
	}
}

type kv struct {
	Key string
	Val any
}

// orderedMap marshals as a JSON object preserving slice order.
type orderedMap []kv

func (o orderedMap) MarshalJSON() ([]byte, error) {
	if len(o) == 0 {
		return []byte("{}"), nil
	}
	buf := []byte{'{'}
	for i, e := range o {
		if i > 0 {
			buf = append(buf, ',')
		}
		k, err := json.Marshal(e.Key)
		if err != nil {
			return nil, err
		}
		buf = append(buf, k...)
		buf = append(buf, ':')
		v, err := json.Marshal(e.Val)
		if err != nil {
			return nil, err
		}
		buf = append(buf, v...)
	}
	buf = append(buf, '}')
	return buf, nil
}
