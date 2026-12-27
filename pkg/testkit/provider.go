package testkit

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Answer is one scripted answer of a Provider.
type Answer struct {
	Text      string
	In, Out   int           // tokens
	Status    int           // an error status, or 0
	Delay     time.Duration // before the first byte
	CutStream bool          // the stream breaks off after the first piece
}

// Asked is a request that a Provider received.
type Asked struct {
	Path   string
	Header http.Header
	Body   map[string]any
}

// Provider is a model provider with an OpenAI-shaped and an Anthropic-shaped route.
type Provider struct {
	URL   string
	mu    sync.Mutex
	next  []Answer
	asked []Asked
}

// FakeProvider starts a Provider. Without a script it answers "ok".
func FakeProvider(t *testing.T) *Provider {
	t.Helper()
	p := &Provider{}
	s := httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(s.Close)
	p.URL = s.URL
	return p
}

// Script sets the next answers, in order.
func (p *Provider) Script(a ...Answer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.next = append(p.next, a...)
}

// Asked returns the requests received so far.
func (p *Provider) Asked() []Asked {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Asked(nil), p.asked...)
}

func (p *Provider) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	p.mu.Lock()
	p.asked = append(p.asked, Asked{r.URL.Path, r.Header.Clone(), body})
	a := Answer{Text: "ok", In: 1, Out: 1}
	if len(p.next) > 0 {
		a, p.next = p.next[0], p.next[1:]
	}
	p.mu.Unlock()

	anthropic := strings.HasSuffix(r.URL.Path, "/messages")
	if !anthropic && !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	select {
	case <-time.After(a.Delay):
	case <-r.Context().Done():
		return
	}
	model, _ := body["model"].(string)
	stream, _ := body["stream"].(bool)
	switch {
	case a.Status != 0:
		send(w, a.Status, map[string]any{"type": "error", "error": map[string]any{"type": "scripted", "message": "scripted failure"}})
	case anthropic && stream:
		events(w, a, true, []any{
			map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "type": "message", "role": "assistant",
				"model": model, "content": []any{}, "usage": map[string]any{"input_tokens": a.In, "output_tokens": 0}}},
			map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}},
			map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": a.Text}},
			map[string]any{"type": "content_block_stop", "index": 0},
			map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}, "usage": map[string]any{"output_tokens": a.Out}},
			map[string]any{"type": "message_stop"}})
	case anthropic:
		send(w, 200, map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": model, "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "text", "text": a.Text}},
			"usage":   map[string]any{"input_tokens": a.In, "output_tokens": a.Out}})
	case stream:
		chunk := func(choices []any, usage any) any {
			return map[string]any{"id": "chatcmpl-1", "object": "chat.completion.chunk", "model": model, "choices": choices, "usage": usage}
		}
		choice := func(delta map[string]any, finish any) []any {
			return []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
		}
		list := []any{chunk(choice(map[string]any{"role": "assistant", "content": a.Text}, nil), nil), chunk(choice(map[string]any{}, "stop"), nil)}
		if o, _ := body["stream_options"].(map[string]any); o["include_usage"] == true {
			list = append(list, chunk([]any{}, usage(a)))
		}
		events(w, a, false, list)
	default:
		send(w, 200, map[string]any{"id": "chatcmpl-1", "object": "chat.completion", "model": model, "usage": usage(a),
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": a.Text}}}})
	}
}

func usage(a Answer) any {
	return map[string]any{"prompt_tokens": a.In, "completion_tokens": a.Out, "total_tokens": a.In + a.Out}
}

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func events(w http.ResponseWriter, a Answer, named bool, list []any) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range list {
		b, _ := json.Marshal(e)
		if m, ok := e.(map[string]any); ok && named {
			_, _ = fmt.Fprintf(w, "event: %s\n", m["type"])
		}
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		_ = http.NewResponseController(w).Flush()
		if a.CutStream {
			panic(http.ErrAbortHandler)
		}
	}
	if !named {
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
}
