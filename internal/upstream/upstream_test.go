package upstream

import "testing"

func TestDetectFromHost(t *testing.T) {
	cases := map[string]Provider{
		"api.anthropic.com":          Anthropic,
		"api.openai.com":             OpenAI,
		"my-thing.openai.azure.com":  OpenAI,
		"localhost:11434":            "",
	}
	for host, want := range cases {
		if got := DetectFromHost(host); got != want {
			t.Errorf("DetectFromHost(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestParseRequest(t *testing.T) {
	body := []byte(`{"model":"claude-opus-4-7","messages":[],"stream":true}`)
	m := ParseRequest(body)
	if m.Model != "claude-opus-4-7" {
		t.Errorf("model: got %q", m.Model)
	}
	if !m.Stream {
		t.Errorf("stream: expected true")
	}
}

func TestParseResponse_Anthropic(t *testing.T) {
	body := []byte(`{"id":"msg_x","model":"claude-opus-4-7","usage":{"input_tokens":120,"output_tokens":40}}`)
	m := ParseResponse(body, Anthropic)
	if m.Model != "claude-opus-4-7" || m.InputTokens != 120 || m.OutputTokens != 40 {
		t.Errorf("got %+v", m)
	}
}

func TestParseResponse_OpenAI(t *testing.T) {
	body := []byte(`{"id":"x","model":"gpt-4o","usage":{"prompt_tokens":120,"completion_tokens":40}}`)
	m := ParseResponse(body, OpenAI)
	if m.Model != "gpt-4o" || m.InputTokens != 120 || m.OutputTokens != 40 {
		t.Errorf("got %+v", m)
	}
}

func TestParseResponse_UnknownProvider(t *testing.T) {
	body := []byte(`{"model":"x","usage":{"input_tokens":7,"output_tokens":3}}`)
	m := ParseResponse(body, "")
	if m.InputTokens != 7 || m.OutputTokens != 3 {
		t.Errorf("got %+v", m)
	}
}
