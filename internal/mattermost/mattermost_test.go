package mattermost

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSendDM(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/hooks/secretkey" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode request: %v", err)
		}
		_, _ = w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)

	if err := NewClient(srv.URL+"/hooks/secretkey").SendDM(context.Background(), " @jane.doe ", "hello"); err != nil {
		t.Fatal(err)
	}
	if got["channel"] != "@jane.doe" || got["text"] != "hello" {
		t.Fatalf("payload = %v", got)
	}
}

func TestSendDM_RejectsInvalidHandle(t *testing.T) {
	c := NewClient("http://127.0.0.1:1/hooks/secretkey")
	for _, h := range []string{"", "@", "~town-square", "two words", "a/b", "@@jane"} {
		if err := c.SendDM(context.Background(), h, "x"); !errors.Is(err, ErrInvalidHandle) {
			t.Errorf("SendDM(%q) = %v, want ErrInvalidHandle", h, err)
		}
	}
}

func TestSendDM_Errors(t *testing.T) {
	t.Run("non-200", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "Invalid webhook", http.StatusForbidden)
		}))
		t.Cleanup(srv.Close)

		err := NewClient(srv.URL+"/hooks/secretkey").SendDM(context.Background(), "jane", "x")
		if err == nil || !strings.Contains(err.Error(), "403") || !strings.Contains(err.Error(), "Invalid webhook") {
			t.Fatalf("err = %v", err)
		}
	})

	t.Run("transport error does not leak the webhook URL", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		url := srv.URL + "/hooks/secretkey"
		srv.Close()

		err := NewClient(url).SendDM(context.Background(), "jane", "x")
		if err == nil {
			t.Fatal("expected an error")
		}
		if strings.Contains(err.Error(), "secretkey") {
			t.Fatalf("error leaks the webhook URL: %v", err)
		}
	})
}

func TestClientFromEnv(t *testing.T) {
	t.Setenv("APP_BAU_BOT_WEBHOOK_URL_VALUE", "")
	t.Setenv("BAU_BOT_WEBHOOK_URL", "")
	if ClientFromEnv() != nil {
		t.Fatal("expected nil client when unconfigured")
	}

	t.Setenv("BAU_BOT_WEBHOOK_URL", "https://chat.example.test/hooks/local")
	if c := ClientFromEnv(); c == nil || c.webhookURL != "https://chat.example.test/hooks/local" {
		t.Fatalf("client = %+v", c)
	}

	t.Setenv("APP_BAU_BOT_WEBHOOK_URL_VALUE", "https://chat.example.test/hooks/charm")
	if c := ClientFromEnv(); c == nil || c.webhookURL != "https://chat.example.test/hooks/charm" {
		t.Fatalf("charm secret must take precedence, got %+v", c)
	}
}
