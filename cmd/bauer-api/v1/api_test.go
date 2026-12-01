package v1

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"bauer/cmd/bauer-api/types"
	"bauer/internal/config"
	"bauer/internal/orchestrator"
	"bauer/internal/workflow"
)

// mockOrchestrator is a test double for orchestrator.Orchestrator. It lets the
// handlers be exercised without touching Google Docs or the network.
type mockOrchestrator struct {
	result *orchestrator.OrchestrationResult
	err    error
}

func (m *mockOrchestrator) Execute(_ context.Context, _ *config.Config) (*orchestrator.OrchestrationResult, error) {
	return m.result, m.err
}

func newRouteConfig(orch orchestrator.Orchestrator, outputDir string) types.RouteConfig {
	return types.RouteConfig{
		APIConfig: types.APIConfig{
			BaseOutputDir: outputDir,
		},
		Orchestrator: orch,
	}
}

// withRequestID attaches a request ID to the request context, mirroring what the
// RequestTrace middleware does in production.
func withRequestID(r *http.Request, id string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), "requestID", id))
}

// TestGetHealth covers GET /api/v1, which reports API liveness.
func TestGetHealth(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/api/v1", nil)
	rec := httptest.NewRecorder()

	GetHealth(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, http.StatusOK, rec.Body.String())
	}

	var resp types.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode health response: %v", err)
	}
	if resp.Code != http.StatusOK {
		t.Errorf("response code = %d, want %d", resp.Code, http.StatusOK)
	}
	if resp.Error != "" {
		t.Errorf("response error = %q, want empty", resp.Error)
	}
}

// TestPost covers POST /api/v1, which triggers the orchestration process.
func TestPost(t *testing.T) {
	payload := struct {
		GithubRepo string `json:"github_repo"`
		DocId      string `json:"doc_id"`
		ParseOnly  bool   `json:"parse_only"`
	}{
		GithubRepo: "canonical/canonical.com",
		DocId:      "1WJ-N_Xkkx4r_6knxW7h200oIDyi4mVMzgh1xYt5xaU0",
		ParseOnly:  true,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	// The mock returns a populated result so ExecuteWorkflow can write the
	// parse-result file; output goes to a temp dir to avoid source-tree artifacts.
	mock := &mockOrchestrator{
		result: &orchestrator.OrchestrationResult{
			ParseResult: &orchestrator.ParseResult{},
		},
	}
	rc := newRouteConfig(mock, t.TempDir())

	WorkflowPost(rc)(rec, withRequestID(req, "test-request-id"))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, http.StatusCreated, rec.Body.String())
	}

	var resp types.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode health response: %v", err)
	}
	if resp.Code != http.StatusCreated {
		t.Errorf("response code = %d, want %d", resp.Code, http.StatusCreated)
	}
	if resp.Error != "" {
		t.Errorf("response error = %q, want empty", resp.Error)
	}
}

// TestPost_RequiresOpenRouterToken verifies that a full run (not parse-only) is
// rejected up front when no model provider is configured, before any work starts.
func TestPost_RequiresOpenRouterToken(t *testing.T) {
	body := []byte(`{"doc_id":"doc-123","github_repo":"canonical/canonical.com"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	rc := newRouteConfig(&mockOrchestrator{}, t.TempDir())
	WorkflowPost(rc)(rec, withRequestID(req, "test-request-id"))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, http.StatusInternalServerError, rec.Body.String())
	}
	var resp types.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp.Error != "model provider not configured" {
		t.Errorf("error = %q", resp.Error)
	}
}

func TestJobTracker(t *testing.T) {
	tr := newJobTracker()

	release, ok := tr.start("job-a")
	if !ok {
		t.Fatal("first start must succeed")
	}
	if _, ok := tr.start("job-a"); ok {
		t.Fatal("a second start of the same job must be rejected")
	}
	if _, ok := tr.start("job-b"); !ok {
		t.Fatal("a different job must not be blocked")
	}

	release()
	release() // releasing twice must be harmless
	if _, ok := tr.start("job-a"); !ok {
		t.Fatal("the job must be startable again after release")
	}
}

// TestPost_JiraFields verifies the Jira fields are accepted, and that a
// jira_url that is not an http(s) URL is rejected before any work starts.
func TestPost_JiraFields(t *testing.T) {
	post := func(t *testing.T, body string) (*httptest.ResponseRecorder, *countingOrchestrator) {
		t.Helper()
		orch := &countingOrchestrator{}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader([]byte(body)))
		WorkflowPost(newRouteConfig(orch, t.TempDir()))(rec, withRequestID(req, "test-request-id"))
		return rec, orch
	}

	t.Run("invalid jira_url", func(t *testing.T) {
		rec, orch := post(t, `{"doc_id":"d","github_repo":"o/r","parse_only":true,"jira_url":"not a url\n- injected"}`)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 (body: %s)", rec.Code, rec.Body.String())
		}
		if orch.calls != 0 {
			t.Error("the workflow must not start for an invalid jira_url")
		}
	})

	t.Run("fields accepted", func(t *testing.T) {
		rec, orch := post(t, `{"doc_id":"d","github_repo":"o/r","parse_only":true,"jira_url":"https://warthogs.atlassian.net/browse/WD-1","assignee_email":"jane@canonical.com"}`)
		if rec.Code == http.StatusBadRequest {
			t.Fatalf("unexpected 400 (body: %s)", rec.Body.String())
		}
		if orch.calls != 1 {
			t.Errorf("orchestrator calls = %d, want 1", orch.calls)
		}
	})
}

func TestValidateJiraURL(t *testing.T) {
	for _, ok := range []string{"", "  ", "https://warthogs.atlassian.net/browse/WD-1", "http://jira.local/browse/X-2"} {
		if _, err := validateJiraURL(ok); err != nil {
			t.Errorf("validateJiraURL(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"WD-1", "javascript:alert(1)", "ftp://host/x", "https://", "https://host/a b"} {
		if _, err := validateJiraURL(bad); err == nil {
			t.Errorf("validateJiraURL(%q) should fail", bad)
		}
	}
}

// TestPost_RejectsDuplicateInFlightJob verifies that a second request for a job
// that is already running gets a 409 and never reaches the orchestrator.
func TestPost_RejectsDuplicateInFlightJob(t *testing.T) {
	t.Setenv("APP_GITHUB_TOKEN", "test-token")

	key, err := workflow.JobKey("canonical/canonical.com", "doc-123")
	if err != nil {
		t.Fatal(err)
	}
	release, ok := inflight.start(key)
	if !ok {
		t.Fatal("test setup: job already running")
	}
	defer release()

	// The same job spelled differently (full URL, different repo case) must collide.
	body := []byte(`{"doc_id":"https://docs.google.com/document/d/doc-123/edit","github_repo":"Canonical/canonical.com"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	orch := &countingOrchestrator{}
	rc := newRouteConfig(orch, t.TempDir())
	rc.APIConfig.OpenRouterToken = "test-token"

	WorkflowPost(rc)(rec, withRequestID(req, "test-request-id"))

	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, http.StatusConflict, rec.Body.String())
	}
	var resp types.WorkflowResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Status != "in_progress" || resp.Error == "" {
		t.Errorf("response = %+v", resp)
	}
	if orch.calls != 0 {
		t.Errorf("orchestrator ran %d times for a duplicate request", orch.calls)
	}
}

// TestPost_ParseOnlyIsNotDeduplicated verifies parse-only requests, which have no
// side effects, are never blocked by a running job.
func TestPost_ParseOnlyIsNotDeduplicated(t *testing.T) {
	key, _ := workflow.JobKey("canonical/canonical.com", "doc-123")
	release, _ := inflight.start(key)
	defer release()

	body := []byte(`{"doc_id":"doc-123","github_repo":"canonical/canonical.com","parse_only":true}`)
	req := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(body))
	rec := httptest.NewRecorder()

	mock := &mockOrchestrator{result: &orchestrator.OrchestrationResult{ParseResult: &orchestrator.ParseResult{}}}
	WorkflowPost(newRouteConfig(mock, t.TempDir()))(rec, withRequestID(req, "test-request-id"))

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d (body: %s)", rec.Code, http.StatusCreated, rec.Body.String())
	}
}

type countingOrchestrator struct{ calls int }

func (c *countingOrchestrator) Execute(_ context.Context, _ *config.Config) (*orchestrator.OrchestrationResult, error) {
	c.calls++
	return nil, context.Canceled
}
