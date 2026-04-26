# llmcache

A local caching proxy for LLM APIs. Drop it in front of Anthropic or OpenAI and stop paying for the same request twice.

```
$ llmcache --upstream https://api.anthropic.com
llmcache listening on http://127.0.0.1:11434 -> https://api.anthropic.com  (mode=record)
dashboard: http://127.0.0.1:11434/__dashboard

$ ANTHROPIC_BASE_URL=http://127.0.0.1:11434 your-app
```

That's it. Identical requests now return from a local SQLite cache. No SaaS, no signup, no API key.

## Why

If you're iterating on an agent loop, debugging a prompt, or running tests in CI, you're sending the same request to the same model over and over. Every call costs money and adds latency. `llmcache` is a transparent reverse proxy that fingerprints requests and serves cached responses on hits.

- **Single static binary.** No CGO, no Docker, no Python.
- **Two modes.** `record` (default) caches as it goes. `--replay` errors on cache miss — perfect for deterministic CI.
- **Streaming aware.** If the client asks for `"stream": true`, it gets a synthesized SSE stream. The cache stores the full response, not raw chunks.
- **Real numbers.** Dashboard at `/__dashboard` shows cache hit rate and dollars saved per model, computed from a built-in price table you can override.

## Install

### From source

```bash
go install github.com/srimur/llmcache/cmd/llmcache@latest
```

### Build locally

```bash
git clone https://github.com/srimur/llmcache
cd llmcache
make build
./bin/llmcache --help
```

## Usage

### Anthropic

```bash
llmcache --upstream https://api.anthropic.com
export ANTHROPIC_BASE_URL=http://127.0.0.1:11434
```

The Anthropic SDK will automatically use this base URL.

### OpenAI

```bash
llmcache --upstream https://api.openai.com
export OPENAI_BASE_URL=http://127.0.0.1:11434/v1
```

### Replay mode (deterministic CI)

```bash
# Record once, locally:
llmcache --upstream https://api.anthropic.com --db ./fixtures.db
# ... run your test suite, populating ./fixtures.db ...

# In CI:
llmcache --upstream https://api.anthropic.com --db ./fixtures.db --replay
# Any cache miss is now a 502 — your tests can't make a network call.
```

Commit `fixtures.db` to your repo (or upload it as a CI artifact). Your tests now run offline, deterministically, in milliseconds.

## How it works

1. Read full request body.
2. Strip ignorable fields (`stream`, `stream_options`).
3. Recursively sort all JSON object keys (so reordering doesn't break caching).
4. SHA256 the canonical bytes — that's your cache key.
5. Lookup → hit returns instantly. Miss forwards to upstream, stores the response, returns it.

The cache is a single SQLite file. No external services.

## Flags

| Flag              | Default                        | What it does                                  |
| ----------------- | ------------------------------ | --------------------------------------------- |
| `--upstream URL`  | (required)                     | Upstream API base URL                         |
| `--addr HOST:PORT`| `127.0.0.1:11434`              | Listen address                                |
| `--db PATH`       | `~/.llmcache/cache.db`         | SQLite cache file                             |
| `--replay`        | `false`                        | Cache-only mode: misses return 502            |
| `--allow-remote`  | `false`                        | Allow binding to non-localhost (no TLS, careful)|
| `--quiet`         | `false`                        | Suppress per-request logs                     |

## Response headers

- `X-LLMCache: hit` — served from cache, non-streaming
- `X-LLMCache: hit-streamed` — served from cache, synthesized SSE stream
- absent — went upstream

## Pricing data

Prices are baked in from public list prices for common models. To override:

```bash
mkdir -p ~/.llmcache
cat > ~/.llmcache/pricing.json <<EOF
{
  "my-custom-model": {"input": 0.50, "output": 2.00}
}
EOF
```

Override values are merged on top of the embedded defaults. Prices are USD per million tokens.

## Caveats

- **Streaming fidelity.** On cache hit, streamed responses are returned as a single SSE chunk, not delta-by-delta. Most SDKs accept this. If you need realistic chunk timing, you don't yet — it's a planned `--replay-streaming` flag.
- **Tool use.** Caching works correctly for tool-using requests (the tool call is part of the response and gets cached). But if your tool's *output* is non-deterministic, the next turn's input will be different and won't hit the cache.
- **Auth headers.** Pass-through. `llmcache` never reads, logs, or touches `Authorization`, `x-api-key`, or `anthropic-version`.

## License

MIT
