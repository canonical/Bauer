// Package directory looks up Canonical employees in directory-api, a GraphQL
// service backed by HR data.
package directory

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"bauer/internal/env"
)

const requestTimeout = 15 * time.Second

const githubByEmailQuery = `query ($filter: EmployeeFilterInput) {
  employees(filter: $filter) {
    email
    github
  }
}`

// ErrNotFound is returned when no employee has the given email.
var ErrNotFound = errors.New("no employee found for email")

// ErrNoGitHubID is returned when the employee has no GitHub username on record.
var ErrNoGitHubID = errors.New("employee has no GitHub username in the directory")

// Client queries directory-api.
type Client struct {
	endpoint   string
	token      string
	httpClient *http.Client
}

// NewClient returns a client for the directory-api at baseURL. baseURL may be
// the service root or the full GraphQL endpoint.
func NewClient(baseURL, token string) *Client {
	return &Client{
		endpoint:   graphQLEndpoint(baseURL),
		token:      token,
		httpClient: &http.Client{Timeout: requestTimeout},
	}
}

// ClientFromEnv builds a client from the environment, or returns nil when
// directory-api is not configured.
//
// Lookup order for each value:
//  1. APP_DIRECTORY_API_URL / APP_DIRECTORY_API_TOKEN_VALUE (charm config; the
//     token is a secret-typed option)
//  2. APP_DIRECTORY_API_TOKEN
//  3. DIRECTORY_API_URL / DIRECTORY_API_TOKEN (local development)
func ClientFromEnv() *Client {
	url := firstNonEmpty(env.GetGoEnv("DIRECTORY_API_URL"), os.Getenv("DIRECTORY_API_URL"))
	token := firstNonEmpty(
		env.GetGoEnv("DIRECTORY_API_TOKEN_VALUE"),
		env.GetGoEnv("DIRECTORY_API_TOKEN"),
		os.Getenv("DIRECTORY_API_TOKEN"),
	)
	if url == "" || token == "" {
		return nil
	}
	return NewClient(url, token)
}

// GitHubUsername returns the GitHub username of the employee with the given
// email address.
func (c *Client) GitHubUsername(ctx context.Context, email string) (string, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "", errors.New("email is empty")
	}

	payload, err := json.Marshal(map[string]any{
		"query":     githubByEmailQuery,
		"variables": map[string]any{"filter": map[string]string{"email": email}},
	})
	if err != nil {
		return "", err
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "token "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("directory-api request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("failed to read directory-api response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("directory-api returned status %d", resp.StatusCode)
	}

	var parsed struct {
		Data struct {
			Employees []struct {
				Email  string  `json:"email"`
				GitHub *string `json:"github"`
			} `json:"employees"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("failed to parse directory-api response: %w", err)
	}
	if len(parsed.Errors) > 0 {
		return "", fmt.Errorf("directory-api error: %s", parsed.Errors[0].Message)
	}

	for _, e := range parsed.Data.Employees {
		if !strings.EqualFold(e.Email, email) {
			continue
		}
		username := ""
		if e.GitHub != nil {
			username = strings.TrimPrefix(strings.TrimSpace(*e.GitHub), "@")
		}
		if username == "" {
			return "", ErrNoGitHubID
		}
		return username, nil
	}
	return "", ErrNotFound
}

func graphQLEndpoint(baseURL string) string {
	u := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !strings.HasSuffix(u, "/graphql") {
		u += "/graphql"
	}
	// directory-api serves the endpoint at "/graphql/"; the bare path redirects
	// and a redirect would drop the POST body.
	return u + "/"
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
