// Package mattermost sends direct messages through the BAU bot, a Mattermost
// incoming webhook.
package mattermost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"bauer/internal/env"
)

const requestTimeout = 15 * time.Second

// ErrInvalidHandle is returned for a handle that is not a plain Mattermost
// username, so a malformed directory entry cannot redirect a message to a
// channel.
var ErrInvalidHandle = errors.New("invalid Mattermost handle")

var handlePattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// Client posts to a Mattermost incoming webhook.
type Client struct {
	webhookURL string
	httpClient *http.Client
}

// NewClient returns a client for the given incoming webhook URL. The URL
// embeds the webhook's secret key.
func NewClient(webhookURL string) *Client {
	return &Client{
		webhookURL: webhookURL,
		httpClient: &http.Client{Timeout: requestTimeout},
	}
}

// ClientFromEnv builds a client from the environment, or returns nil when the
// webhook is not configured.
//
// Lookup order:
//  1. APP_BAU_BOT_WEBHOOK_URL_VALUE (charm secret option "bau-bot-webhook-url")
//  2. BAU_BOT_WEBHOOK_URL (local development)
func ClientFromEnv() *Client {
	webhookURL := strings.TrimSpace(env.GetGoEnv("BAU_BOT_WEBHOOK_URL_VALUE"))
	if webhookURL == "" {
		webhookURL = strings.TrimSpace(os.Getenv("BAU_BOT_WEBHOOK_URL"))
	}
	if webhookURL == "" {
		return nil
	}
	return NewClient(webhookURL)
}

// SendDM sends text as a direct message to the Mattermost user with the given
// handle (with or without a leading "@").
//
// Errors never contain the webhook URL, because it is a secret and callers log
// them.
func (c *Client) SendDM(ctx context.Context, handle, text string) error {
	handle = strings.TrimPrefix(strings.TrimSpace(handle), "@")
	if !handlePattern.MatchString(handle) {
		return ErrInvalidHandle
	}

	payload, err := json.Marshal(map[string]string{
		"text":    text,
		"channel": "@" + handle,
	})
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.webhookURL, bytes.NewReader(payload))
	if err != nil {
		return errors.New("failed to build Mattermost request")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		// *url.Error carries the request URL; keep only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return fmt.Errorf("mattermost request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("mattermost returned status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}
