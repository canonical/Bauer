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

const employeeByEmailQuery = `query ($filter: EmployeeFilterInput) {
  employees(filter: $filter) {
    name
    email
    github
    mattermost
  }
}`

// ErrNotFound is returned when no employee has the given email.
var ErrNotFound = errors.New("no employee found for email")

// ErrNoGitHubID is returned when the employee has no GitHub username on record.
var ErrNoGitHubID = errors.New("employee has no GitHub username in the directory")

// Employee is the subset of a directory-api employee record Bauer needs. The
// GitHub and Mattermost handles are normalised (trimmed, no leading "@") and
// empty when the employee has none on record.
type Employee struct {
	Name       string
	Email      string
	GitHub     string
	Mattermost string
}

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
	employee, err := c.EmployeeByEmail(ctx, email)
	if err != nil {
		return "", err
	}
	if employee.GitHub == "" {
		return "", ErrNoGitHubID
	}
	return employee.GitHub, nil
}

// EmployeeByEmail returns the employee with the given email address, or
// ErrNotFound when there is none.
func (c *Client) EmployeeByEmail(ctx context.Context, email string) (*Employee, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil, errors.New("email is empty")
	}

	payload, err := json.Marshal(map[string]any{
		"query":     employeeByEmailQuery,
		"variables": map[string]any{"filter": map[string]string{"email": email}},
	})
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "token "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("directory-api request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("failed to read directory-api response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("directory-api returned status %d", resp.StatusCode)
	}

	var parsed struct {
		Data struct {
			Employees []struct {
				Name       string  `json:"name"`
				Email      string  `json:"email"`
				GitHub     *string `json:"github"`
				Mattermost *string `json:"mattermost"`
			} `json:"employees"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("failed to parse directory-api response: %w", err)
	}
	if len(parsed.Errors) > 0 {
		return nil, fmt.Errorf("directory-api error: %s", parsed.Errors[0].Message)
	}

	for _, e := range parsed.Data.Employees {
		if !strings.EqualFold(e.Email, email) {
			continue
		}
		return &Employee{
			Name:       strings.TrimSpace(e.Name),
			Email:      e.Email,
			GitHub:     handle(e.GitHub),
			Mattermost: handle(e.Mattermost),
		}, nil
	}
	return nil, ErrNotFound
}

// handle normalises a chat/VCS handle: trimmed, without a leading "@".
func handle(v *string) string {
	if v == nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(*v), "@")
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
