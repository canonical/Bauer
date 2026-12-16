package v1

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"bauer/cmd/bauer-api/types"
	"bauer/internal/directory"
	"bauer/internal/mattermost"
)

const janeRecord = `{"data":{"employees":[{"name":"Jane Doe","email":"jane@canonical.com","github":"janedoe","mattermost":"jane.doe"}]}}`

// notifyFixture wires the notify handlers to fake directory-api and Mattermost
// servers and records what they receive.
type notifyFixture struct {
	rc          types.RouteConfig
	directory   atomic.Int32
	messages    []map[string]string
	directoryEP *httptest.Server
}

func newNotifyFixture(t *testing.T, directoryStatus int, directoryBody string, mattermostStatus int) *notifyFixture {
	t.Helper()
	f := &notifyFixture{}

	dir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.directory.Add(1)
		w.WriteHeader(directoryStatus)
		_, _ = w.Write([]byte(directoryBody))
	}))
	t.Cleanup(dir.Close)

	mm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg map[string]string
		if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
			t.Errorf("decode webhook payload: %v", err)
		}
		f.messages = append(f.messages, msg)
		w.WriteHeader(mattermostStatus)
	}))
	t.Cleanup(mm.Close)

	f.rc = types.RouteConfig{APIConfig: types.APIConfig{
		Directory:  directory.NewClient(dir.URL, "secret"),
		Mattermost: mattermost.NewClient(mm.URL + "/hooks/key"),
	}}
	return f
}

func (f *notifyFixture) post(handler func(types.RouteConfig) func(http.ResponseWriter, *http.Request), body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/notify", bytes.NewReader([]byte(body)))
	rec := httptest.NewRecorder()
	handler(f.rc)(rec, withRequestID(req, "test-request-id"))
	return rec
}

func wantStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, want, rec.Body.String())
	}
}

func TestNotifyBAU_Success(t *testing.T) {
	f := newNotifyFixture(t, 200, janeRecord, 200)

	rec := f.post(NotifyBAUPost, `{"jira_task_id":"WD-123","assignee_email":"jane@canonical.com","jira_url":"https://warthogs.atlassian.net/browse/WD-123"}`)

	wantStatus(t, rec, http.StatusOK)
	if len(f.messages) != 1 {
		t.Fatalf("webhook calls = %d, want 1", len(f.messages))
	}
	want := "Hi Jane Doe,\n" +
		"You have been assigned a BAU task [WD-123](https://warthogs.atlassian.net/browse/WD-123).\n" +
		"Please check the task details and take necessary actions."
	if f.messages[0]["text"] != want || f.messages[0]["channel"] != "@jane.doe" {
		t.Fatalf("message = %v", f.messages[0])
	}
}

func TestNotifyBAU_WithoutJiraURL(t *testing.T) {
	f := newNotifyFixture(t, 200, janeRecord, 200)

	wantStatus(t, f.post(NotifyBAUPost, `{"jira_task_id":"WD-123","assignee_email":"jane@canonical.com"}`), http.StatusOK)

	if got := f.messages[0]["text"]; !strings.Contains(got, "assigned a BAU task WD-123.\n") || strings.Contains(got, "](") {
		t.Fatalf("text = %q, want the plain task ID without a link", got)
	}
}

func TestNotifyBauer_Success(t *testing.T) {
	f := newNotifyFixture(t, 200, janeRecord, 200)

	rec := f.post(NotifyBauerPost, `{"jira_task_id":"WD-123","assignee_email":"jane@canonical.com","bauer_issue_url":"https://github.com/canonical/some-repo/issues/123"}`)

	wantStatus(t, rec, http.StatusOK)
	want := "Hi Jane Doe,\n\n" +
		"Bauer has created a GitHub issue to apply the doc suggestions for WD-123:\n\n" +
		"https://github.com/canonical/some-repo/issues/123\n\n" +
		"GitHub Copilot has been assigned and will open a pull request against this issue shortly.\n\n" +
		"Watch the issue above for the linked PR once it's ready for review."
	if len(f.messages) != 1 || f.messages[0]["text"] != want || f.messages[0]["channel"] != "@jane.doe" {
		t.Fatalf("messages = %v", f.messages)
	}
}

// TestNotify_InvalidRequests verifies bad input is rejected before directory-api
// or Mattermost is contacted.
func TestNotify_InvalidRequests(t *testing.T) {
	tests := []struct {
		name    string
		handler func(types.RouteConfig) func(http.ResponseWriter, *http.Request)
		body    string
	}{
		{"bau: bad task id", NotifyBAUPost, `{"jira_task_id":"wd-1","assignee_email":"jane@canonical.com"}`},
		{"bau: task id with injected text", NotifyBAUPost, `{"jira_task_id":"WD-1\nhttps://evil","assignee_email":"jane@canonical.com"}`},
		{"bau: missing email", NotifyBAUPost, `{"jira_task_id":"WD-1"}`},
		{"bau: display-name email", NotifyBAUPost, `{"jira_task_id":"WD-1","assignee_email":"Jane <jane@canonical.com>"}`},
		{"bau: bad jira_url", NotifyBAUPost, `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com","jira_url":"javascript:alert(1)"}`},
		{"bau: unknown field", NotifyBAUPost, `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com","channel":"~town-square"}`},
		{"bau: not json", NotifyBAUPost, `nope`},
		{"bauer: missing issue url", NotifyBauerPost, `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com"}`},
		{"bauer: bad issue url", NotifyBauerPost, `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com","bauer_issue_url":"not a url"}`},
		{"bauer: unknown field", NotifyBauerPost, `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com","bauer_issue_url":"https://github.com/o/r/issues/1","jira_url":"https://x.test"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newNotifyFixture(t, 200, janeRecord, 200)

			wantStatus(t, f.post(tt.handler, tt.body), http.StatusBadRequest)
			if f.directory.Load() != 0 || len(f.messages) != 0 {
				t.Errorf("upstreams contacted for an invalid request (directory=%d, webhook=%d)", f.directory.Load(), len(f.messages))
			}
		})
	}
}

func TestNotify_UpstreamFailures(t *testing.T) {
	const body = `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com"}`

	tests := []struct {
		name            string
		directoryStatus int
		directoryBody   string
		mattermost      int
		want            int
		wantWebhook     int
	}{
		{"unknown employee", 200, `{"data":{"employees":[]}}`, 200, http.StatusNotFound, 0},
		{"no mattermost handle", 200, `{"data":{"employees":[{"name":"Jane","email":"jane@canonical.com","mattermost":null}]}}`, 200, http.StatusNotFound, 0},
		{"unusable mattermost handle", 200, `{"data":{"employees":[{"name":"Jane","email":"jane@canonical.com","mattermost":"~town-square"}]}}`, 200, http.StatusNotFound, 0},
		{"directory-api down", 500, `boom`, 200, http.StatusBadGateway, 0},
		{"webhook rejects", 200, janeRecord, 403, http.StatusBadGateway, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newNotifyFixture(t, tt.directoryStatus, tt.directoryBody, tt.mattermost)

			rec := f.post(NotifyBAUPost, body)

			wantStatus(t, rec, tt.want)
			if len(f.messages) != tt.wantWebhook {
				t.Errorf("webhook calls = %d, want %d", len(f.messages), tt.wantWebhook)
			}
			var resp types.Response
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Error == "" {
				t.Errorf("want a JSON error body, got %q (%v)", rec.Body.String(), err)
			}
			if strings.Contains(rec.Body.String(), "hooks/key") {
				t.Errorf("response leaks the webhook URL: %s", rec.Body.String())
			}
		})
	}
}

func TestNotify_NotConfigured(t *testing.T) {
	const body = `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com"}`

	t.Run("no directory-api", func(t *testing.T) {
		f := newNotifyFixture(t, 200, janeRecord, 200)
		f.rc.APIConfig.Directory = nil
		wantStatus(t, f.post(NotifyBAUPost, body), http.StatusServiceUnavailable)
	})

	t.Run("no webhook", func(t *testing.T) {
		f := newNotifyFixture(t, 200, janeRecord, 200)
		f.rc.APIConfig.Mattermost = nil
		wantStatus(t, f.post(NotifyBauerPost, `{"jira_task_id":"WD-1","assignee_email":"jane@canonical.com","bauer_issue_url":"https://github.com/o/r/issues/1"}`), http.StatusServiceUnavailable)
		if f.directory.Load() != 0 {
			t.Error("directory-api must not be queried when the webhook is missing")
		}
	})
}
