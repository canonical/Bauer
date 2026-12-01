// Package openrouter is a small client for OpenRouter's OpenAI-compatible
// chat completions API, including tool calling.
package openrouter

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	// DefaultBaseURL is the OpenRouter API root.
	DefaultBaseURL = "https://openrouter.ai/api/v1"

	//
	// DefaultModel is used when no model is configured. It must support tool
	// calling.
	// deepseek-v4.1-flash-1017(about $0.005 per run versus about $0.10 for Sonnet).
	DefaultModel = "deepseek/deepseek-v4.1-flash-1017"

	maxAttempts      = 3
	maxResponseBytes = 16 << 20
)

// Config configures a Client.
type Config struct {
	APIKey  string
	Model   string // defaults to DefaultModel
	BaseURL string // defaults to DefaultBaseURL

	// HTTPClient overrides the default client (120s timeout per request).
	HTTPClient *http.Client
}

// Client calls the OpenRouter chat completions endpoint.
type Client struct {
	apiKey  string
	model   string
	baseURL string
	http    *http.Client

	// retryDelay returns how long to wait before retry number attempt (1-based).
	retryDelay func(attempt int) time.Duration
}

// NewClient returns a Client. It fails if no API key is provided.
func NewClient(cfg Config) (*Client, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("openrouter: API key is required")
	}
	c := &Client{
		apiKey:  cfg.APIKey,
		model:   cfg.Model,
		baseURL: cfg.BaseURL,
		http:    cfg.HTTPClient,
		retryDelay: func(attempt int) time.Duration {
			return time.Duration(1<<attempt) * time.Second
		},
	}
	if c.model == "" {
		c.model = DefaultModel
	}
	if c.baseURL == "" {
		c.baseURL = DefaultBaseURL
	}
	if c.http == nil {
		c.http = &http.Client{Timeout: 120 * time.Second}
	}
	return c, nil
}

// Model returns the model used when a request does not set one.
func (c *Client) Model() string { return c.model }

// Message is a single chat message.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`

	// CacheBreakpoint marks the end of a large, stable prefix so providers that
	// support prompt caching (e.g. Anthropic) can reuse it across requests.
	CacheBreakpoint bool `json:"-"`
}

// MarshalJSON emits Content as a single cacheable text part when
// CacheBreakpoint is set, and as a plain string otherwise.
func (m Message) MarshalJSON() ([]byte, error) {
	type plain Message
	if !m.CacheBreakpoint || m.Content == "" {
		return json.Marshal(plain(m))
	}
	type part struct {
		Type         string            `json:"type"`
		Text         string            `json:"text"`
		CacheControl map[string]string `json:"cache_control"`
	}
	return json.Marshal(struct {
		plain
		Content []part `json:"content"`
	}{
		plain: plain(m),
		Content: []part{{
			Type:         "text",
			Text:         m.Content,
			CacheControl: map[string]string{"type": "ephemeral"},
		}},
	})
}

// ToolCall is a function call requested by the model.
type ToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function FunctionCall `json:"function"`
}

// FunctionCall names the function and carries its JSON-encoded arguments.
type FunctionCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Tool declares a function the model may call.
type Tool struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// ToolFunction describes a callable function; Parameters is a JSON Schema object.
type ToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  map[string]any `json:"parameters"`
}

// ChatRequest is a chat completions request.
type ChatRequest struct {
	Model       string    `json:"model,omitempty"`
	Messages    []Message `json:"messages"`
	Tools       []Tool    `json:"tools,omitempty"`
	ToolChoice  string    `json:"tool_choice,omitempty"`
	MaxTokens   int       `json:"max_tokens,omitempty"`
	Temperature *float64  `json:"temperature,omitempty"`
}

// Usage reports token consumption and, when available, cost in USD.
type Usage struct {
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	TotalTokens      int     `json:"total_tokens"`
	Cost             float64 `json:"cost"`
}

// Choice is one completion alternative.
type Choice struct {
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// ChatResponse is a chat completions response.
type ChatResponse struct {
	Model   string   `json:"model"`
	Choices []Choice `json:"choices"`
	Usage   Usage    `json:"usage"`
}

// APIError is an error reported by OpenRouter.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("openrouter: HTTP %d: %s", e.StatusCode, e.Message)
}

func (e *APIError) retryable() bool {
	switch e.StatusCode {
	case http.StatusRequestTimeout, http.StatusTooManyRequests,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// Chat sends req and returns the first choice's response. Transient failures
// (rate limiting, 5xx gateway errors, network errors) are retried.
func (c *Client) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	if req.Model == "" {
		req.Model = c.model
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("openrouter: encode request: %w", err)
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		resp, err := c.do(ctx, body)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil || attempt == maxAttempts || !isRetryable(err) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(c.retryDelay(attempt)):
		}
	}
	return nil, lastErr
}

func isRetryable(err error) bool {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.retryable()
	}
	// Anything that is not an API-level error is a transport failure.
	return true
}

func (c *Client) do(ctx context.Context, body []byte) (*ChatResponse, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("openrouter: build request: %w", err)
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Title", "Bauer")

	httpResp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("openrouter: request failed: %w", err)
	}
	defer httpResp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(httpResp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("openrouter: read response: %w", err)
	}

	var envelope struct {
		ChatResponse
		Error *struct {
			Message string `json:"message"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	decodeErr := json.Unmarshal(raw, &envelope)

	// OpenRouter can report failures with a 200 status and an error object.
	if envelope.Error != nil {
		status := httpResp.StatusCode
		if code, ok := envelope.Error.Code.(float64); ok && status == http.StatusOK {
			status = int(code)
		}
		return nil, &APIError{StatusCode: status, Message: envelope.Error.Message}
	}
	if httpResp.StatusCode != http.StatusOK {
		return nil, &APIError{StatusCode: httpResp.StatusCode, Message: truncate(string(raw), 500)}
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("openrouter: decode response: %w", decodeErr)
	}
	if len(envelope.Choices) == 0 {
		return nil, &APIError{StatusCode: httpResp.StatusCode, Message: "response contained no choices"}
	}
	return &envelope.ChatResponse, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
