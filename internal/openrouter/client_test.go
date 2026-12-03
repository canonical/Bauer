package openrouter

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func newTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := NewClient(Config{APIKey: "test-key", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	c.retryDelay = func(int) time.Duration { return time.Millisecond }
	return c
}

func TestNewClient_RequiresAPIKey(t *testing.T) {
	if _, err := NewClient(Config{}); err == nil {
		t.Fatal("expected error for empty API key")
	}
}

func TestChat_SendsRequestAndParsesToolCalls(t *testing.T) {
	var gotAuth, gotPath string
	var gotBody map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(`{
			"model": "m",
			"choices": [{"finish_reason": "tool_calls", "message": {
				"role": "assistant",
				"tool_calls": [{"id": "call_1", "type": "function",
					"function": {"name": "read_file", "arguments": "{\"path\":\"a.html\"}"}}]
			}}],
			"usage": {"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12, "cost": 0.5}
		}`))
	})

	resp, err := c.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools:    []Tool{{Type: "function", Function: ToolFunction{Name: "read_file", Parameters: map[string]any{"type": "object"}}}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}

	if gotAuth != "Bearer test-key" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotPath != "/chat/completions" {
		t.Errorf("path = %q", gotPath)
	}
	if gotBody["model"] != DefaultModel {
		t.Errorf("model = %v, want default %q", gotBody["model"], DefaultModel)
	}
	calls := resp.Choices[0].Message.ToolCalls
	if len(calls) != 1 || calls[0].Function.Name != "read_file" || calls[0].ID != "call_1" {
		t.Fatalf("unexpected tool calls: %+v", calls)
	}
	if resp.Usage.TotalTokens != 12 || resp.Usage.Cost != 0.5 {
		t.Errorf("unexpected usage: %+v", resp.Usage)
	}
}

func TestChat_RetriesTransientErrors(t *testing.T) {
	var calls int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&calls, 1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"message":"overloaded","code":503}}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"}}]}`))
	})

	resp, err := c.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Choices[0].Message.Content != "ok" || atomic.LoadInt32(&calls) != 3 {
		t.Errorf("content=%q calls=%d", resp.Choices[0].Message.Content, calls)
	}
}

func TestChat_DoesNotRetryClientErrors(t *testing.T) {
	var calls int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"invalid key","code":401}}`))
	})

	_, err := c.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("err = %v, want 401 APIError", err)
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Errorf("calls = %d, want 1", calls)
	}
}

func TestChat_ErrorObjectWithOKStatus(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"error":{"message":"no credits","code":402}}`))
	})

	_, err := c.Chat(context.Background(), ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusPaymentRequired {
		t.Fatalf("err = %v, want 402 APIError", err)
	}
}

func TestMessageMarshal(t *testing.T) {
	t.Run("plain content stays a string", func(t *testing.T) {
		b, _ := json.Marshal(Message{Role: "user", Content: "hello"})
		if string(b) != `{"role":"user","content":"hello"}` {
			t.Errorf("got %s", b)
		}
	})

	t.Run("cache breakpoint becomes a cacheable text part", func(t *testing.T) {
		b, err := json.Marshal(Message{Role: "user", Content: "big", CacheBreakpoint: true})
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Role    string `json:"role"`
			Content []struct {
				Type         string            `json:"type"`
				Text         string            `json:"text"`
				CacheControl map[string]string `json:"cache_control"`
			} `json:"content"`
		}
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatalf("unexpected shape %s: %v", b, err)
		}
		if got.Role != "user" || len(got.Content) != 1 || got.Content[0].Text != "big" ||
			got.Content[0].CacheControl["type"] != "ephemeral" {
			t.Errorf("got %s", b)
		}
	})

	t.Run("tool result keeps its call id", func(t *testing.T) {
		b, _ := json.Marshal(Message{Role: "tool", ToolCallID: "c1", Content: "done"})
		if string(b) != `{"role":"tool","content":"done","tool_call_id":"c1"}` {
			t.Errorf("got %s", b)
		}
	})
}
