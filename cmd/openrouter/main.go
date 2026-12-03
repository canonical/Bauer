// Command openrouter-sample is a minimal example of calling an OpenRouter
// model from Go using the OpenAI-compatible chat completions API.
//
// Usage:
//
//	go run ./cmd/openrouter-sample -prompt "Explain Go interfaces in one sentence"
//	go run ./cmd/openrouter-sample -model anthropic/claude-sonnet-4.5 -prompt "hi"
//
// The token is read from OPENROUTER_TOKEN (or APP_OPENROUTER_TOKEN), falling
// back to .env.local in the repository root.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	openRouterURL = "https://openrouter.ai/api/v1/chat/completions"
	defaultModel  = "openai/gpt-4o-mini"
)

type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message chatMessage `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int     `json:"prompt_tokens"`
		CompletionTokens int     `json:"completion_tokens"`
		TotalTokens      int     `json:"total_tokens"`
		Cost             float64 `json:"cost"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
		Code    int    `json:"code"`
	} `json:"error"`
}

func main() {
	prompt := flag.String("prompt", "In two sentences, explain what the Bauer project does.", "prompt to send to the model")
	model := flag.String("model", defaultModel, "OpenRouter model ID, e.g. openai/gpt-4o-mini")
	flag.Parse()

	token := os.Getenv("OPENROUTER_TOKEN")
	if token == "" {
		token = os.Getenv("APP_OPENROUTER_TOKEN")
	}
	if token == "" {
		token = loadDotEnvValue(".env.local", "OPENROUTER_TOKEN")
	}
	if token == "" {
		fmt.Fprintln(os.Stderr, "missing OPENROUTER_TOKEN (set it in the environment or .env.local)")
		os.Exit(1)
	}

	body, err := json.Marshal(chatRequest{
		Model:    *model,
		Messages: []chatMessage{{Role: "user", Content: *prompt}},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "encode request: %v\n", err)
		os.Exit(1)
	}

	req, err := http.NewRequest(http.MethodPost, openRouterURL, bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(os.Stderr, "build request: %v\n", err)
		os.Exit(1)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	client := &http.Client{Timeout: 120 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "request failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read response: %v\n", err)
		os.Exit(1)
	}

	var out chatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		fmt.Fprintf(os.Stderr, "decode response (HTTP %d): %v\n%s\n", resp.StatusCode, err, raw)
		os.Exit(1)
	}
	if out.Error != nil {
		fmt.Fprintf(os.Stderr, "openrouter error (HTTP %d): %s\n", resp.StatusCode, out.Error.Message)
		os.Exit(1)
	}
	if resp.StatusCode != http.StatusOK || len(out.Choices) == 0 {
		fmt.Fprintf(os.Stderr, "unexpected response (HTTP %d):\n%s\n", resp.StatusCode, raw)
		os.Exit(1)
	}

	fmt.Printf("model: %s\n\n%s\n\n", out.Model, out.Choices[0].Message.Content)
	fmt.Printf("tokens: %d prompt + %d completion = %d total\n",
		out.Usage.PromptTokens, out.Usage.CompletionTokens, out.Usage.TotalTokens)
	if out.Usage.Cost > 0 {
		fmt.Printf("cost: $%.6f\n", out.Usage.Cost)
	}
}

// loadDotEnvValue returns key's value from a dotenv-style file, or "" if the
// file or key is absent.
func loadDotEnvValue(path, key string) string {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(name) != key {
			continue
		}
		return strings.Trim(strings.TrimSpace(value), `"'`)
	}
	return ""
}
