package hashing

import "testing"

func TestKey_StableAcrossKeyOrder(t *testing.T) {
	a := []byte(`{"model":"claude-opus-4-7","messages":[{"role":"user","content":"hi"}],"max_tokens":100}`)
	b := []byte(`{"max_tokens":100,"messages":[{"role":"user","content":"hi"}],"model":"claude-opus-4-7"}`)

	ka, err := Key(a)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := Key(b)
	if err != nil {
		t.Fatal(err)
	}
	if ka != kb {
		t.Errorf("expected equal keys for reordered JSON\n  a=%s\n  b=%s", ka, kb)
	}
}

func TestKey_DifferentForDifferentContent(t *testing.T) {
	a := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}]}`)
	b := []byte(`{"model":"x","messages":[{"role":"user","content":"hello"}]}`)
	ka, _ := Key(a)
	kb, _ := Key(b)
	if ka == kb {
		t.Errorf("expected different keys for different content")
	}
}

func TestKey_StreamFieldIgnored(t *testing.T) {
	a := []byte(`{"model":"x","messages":[],"stream":true}`)
	b := []byte(`{"model":"x","messages":[],"stream":false}`)
	c := []byte(`{"model":"x","messages":[]}`)
	ka, _ := Key(a)
	kb, _ := Key(b)
	kc, _ := Key(c)
	if !(ka == kb && kb == kc) {
		t.Errorf("stream field should not affect key: %s %s %s", ka, kb, kc)
	}
}

func TestKey_NestedReorder(t *testing.T) {
	a := []byte(`{"messages":[{"content":"hi","role":"user"}],"model":"x"}`)
	b := []byte(`{"model":"x","messages":[{"role":"user","content":"hi"}]}`)
	ka, _ := Key(a)
	kb, _ := Key(b)
	if ka != kb {
		t.Errorf("nested object reorder should not affect key: %s vs %s", ka, kb)
	}
}
