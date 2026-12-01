package directory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func serve(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql/" {
			t.Errorf("path = %q, want /graphql/", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "token secret" {
			t.Errorf("Authorization = %q", got)
		}
		var req struct {
			Variables struct {
				Filter map[string]string `json:"filter"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if req.Variables.Filter["email"] != "jane@canonical.com" {
			t.Errorf("filter = %v", req.Variables.Filter)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, "secret")
}

func TestGitHubUsername(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		want    string
		wantErr error
		anyErr  bool
	}{
		{name: "found", status: 200, body: `{"data":{"employees":[{"email":"Jane@Canonical.com","github":"@janedoe"}]}}`, want: "janedoe"},
		{name: "not found", status: 200, body: `{"data":{"employees":[]}}`, wantErr: ErrNotFound},
		{name: "no github id", status: 200, body: `{"data":{"employees":[{"email":"jane@canonical.com","github":null}]}}`, wantErr: ErrNoGitHubID},
		{name: "graphql error", status: 400, body: `{"errors":[{"message":"boom"}]}`, anyErr: true},
		{name: "unauthorized", status: 401, body: `{"message":"Unauthorized"}`, anyErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := serve(t, tt.status, tt.body).GitHubUsername(context.Background(), "jane@canonical.com")
			switch {
			case tt.anyErr:
				if err == nil {
					t.Fatal("expected an error")
				}
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
			default:
				if err != nil || got != tt.want {
					t.Fatalf("got %q, %v; want %q", got, err, tt.want)
				}
			}
		})
	}
}

func TestGraphQLEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"https://directory.wpe.internal":          "https://directory.wpe.internal/graphql/",
		"https://directory.wpe.internal/":         "https://directory.wpe.internal/graphql/",
		"https://directory.wpe.internal/graphql":  "https://directory.wpe.internal/graphql/",
		"https://directory.wpe.internal/graphql/": "https://directory.wpe.internal/graphql/",
	} {
		if got := graphQLEndpoint(in); got != want {
			t.Errorf("graphQLEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClientFromEnv(t *testing.T) {
	t.Setenv("APP_DIRECTORY_API_URL", "")
	t.Setenv("DIRECTORY_API_URL", "")
	t.Setenv("APP_DIRECTORY_API_TOKEN_VALUE", "")
	t.Setenv("APP_DIRECTORY_API_TOKEN", "")
	t.Setenv("DIRECTORY_API_TOKEN", "")
	if ClientFromEnv() != nil {
		t.Fatal("expected nil client when unconfigured")
	}

	t.Setenv("DIRECTORY_API_URL", "https://example.test")
	if ClientFromEnv() != nil {
		t.Fatal("expected nil client without a token")
	}
	t.Setenv("DIRECTORY_API_TOKEN", "t")
	if ClientFromEnv() == nil {
		t.Fatal("expected a client when URL and token are set")
	}
}
