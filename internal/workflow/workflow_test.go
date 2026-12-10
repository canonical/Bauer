package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bauer/internal/config"
	"bauer/internal/gdocs"
	"bauer/internal/github"
	"bauer/internal/openrouter"
	"bauer/internal/orchestrator"
)

// mockOrchestrator is a test double for orchestrator.Orchestrator. It records
// the config it was called with and returns canned results, so the workflow's
// parse phase can be exercised without touching Google Docs or the network.
type mockOrchestrator struct {
	result *orchestrator.OrchestrationResult
	err    error
	gotCfg *config.Config
}

func (m *mockOrchestrator) Execute(_ context.Context, cfg *config.Config) (*orchestrator.OrchestrationResult, error) {
	m.gotCfg = cfg
	return m.result, m.err
}

// parseResultWith builds an OrchestrationResult carrying a ParseResult with the
// given number of actionable suggestions.
func parseResultWith(suggestionCount int) *orchestrator.OrchestrationResult {
	suggestions := make([]orchestrator.SimplifiedActionableSuggestion, suggestionCount)
	for i := range suggestions {
		suggestions[i] = orchestrator.SimplifiedActionableSuggestion{ID: "suggestion"}
	}
	return &orchestrator.OrchestrationResult{
		ParseResult: &orchestrator.ParseResult{
			Metadata:              orchestrator.ParseResultMetadata{DocumentTitle: "Test Doc", DocumentID: "doc-123"},
			ActionableSuggestions: suggestions,
		},
		ParseOnly: true,
	}
}

func TestExecuteWorkflow_ParseOnly(t *testing.T) {
	outputDir := t.TempDir()
	orch := &mockOrchestrator{result: parseResultWith(2)}

	input := WorkflowInput{
		DocID:     "doc-123",
		OutputDir: outputDir,
		ParseOnly: true,
	}

	output, err := ExecuteWorkflow(context.Background(), input, orch)
	if err != nil {
		t.Fatalf("ExecuteWorkflow returned error: %v", err)
	}

	if output.Status != "success" {
		t.Errorf("Status = %q, want %q (errors: %v)", output.Status, "success", output.Errors)
	}

	if output.BauerResult.TotalSuggestions != 2 {
		t.Errorf("TotalSuggestions = %d, want 2", output.BauerResult.TotalSuggestions)
	}

	// The workflow must force parse-only on the orchestrator config regardless
	// of how the orchestrator is otherwise configured.
	if orch.gotCfg == nil || !orch.gotCfg.ParseOnly {
		t.Errorf("orchestrator was not invoked with ParseOnly=true; gotCfg=%+v", orch.gotCfg)
	}

	// The parse result file must be written and reported. outputDir comes from
	// t.TempDir(), which is already absolute, so it matches OutputFile directly.
	wantPath := filepath.Join(outputDir, "bauer-parse-result.json")
	if output.OutputFile != wantPath {
		t.Errorf("OutputFile = %q, want %q", output.OutputFile, wantPath)
	}

	data, statErr := os.ReadFile(wantPath)
	if statErr != nil {
		t.Fatalf("expected parse result file at %s: %v", wantPath, statErr)
	}

	var trimmed orchestrator.TrimmedParseResult
	if jsonErr := json.Unmarshal(data, &trimmed); jsonErr != nil {
		t.Fatalf("parse result file is not valid TrimmedParseResult JSON: %v", jsonErr)
	}
	if trimmed.DocumentTitle != "Test Doc" {
		t.Errorf("written DocumentTitle = %q, want %q", trimmed.DocumentTitle, "Test Doc")
	}
}

func TestExecuteWorkflow_OrchestratorError(t *testing.T) {
	orch := &mockOrchestrator{err: context.DeadlineExceeded}

	input := WorkflowInput{
		DocID:     "doc-123",
		OutputDir: t.TempDir(),
		ParseOnly: true,
	}

	output, err := ExecuteWorkflow(context.Background(), input, orch)
	if err == nil {
		t.Fatal("expected error from ExecuteWorkflow when orchestrator fails, got nil")
	}
	if output.Status != "failed" {
		t.Errorf("Status = %q, want %q", output.Status, "failed")
	}
	if len(output.Errors) == 0 {
		t.Error("expected output.Errors to be populated on failure")
	}
}

func TestExecuteWorkflow_RequiresOpenRouterTokenUnlessParseOnly(t *testing.T) {
	orch := &mockOrchestrator{result: parseResultWith(1)}

	output, err := ExecuteWorkflow(context.Background(), WorkflowInput{
		DocID:      "doc-123",
		GitHubRepo: "owner/repo",
		OutputDir:  t.TempDir(),
	}, orch)
	if err == nil {
		t.Fatal("expected an error when the OpenRouter token is missing")
	}
	if output.Status != "failed" || len(output.Errors) == 0 {
		t.Errorf("Status = %q, Errors = %v", output.Status, output.Errors)
	}
	if orch.gotCfg != nil {
		t.Error("the document must not be parsed before configuration is validated")
	}
}

func TestExecuteWorkflow_NoSuggestionsCreatesNoPullRequest(t *testing.T) {
	result := parseResultWith(0)
	result.ExtractionResult = &gdocs.ProcessingResult{DocumentTitle: "Empty doc"}
	orch := &mockOrchestrator{result: result}

	output, err := ExecuteWorkflow(context.Background(), WorkflowInput{
		DocID:           "doc-123",
		GitHubRepo:      "owner/repo",
		OpenRouterToken: "test-token",
		OutputDir:       t.TempDir(),
	}, orch)
	if err != nil {
		t.Fatalf("ExecuteWorkflow: %v", err)
	}
	if output.Status != "success" || output.FinalizationInfo.PullRequest.URL != "" {
		t.Errorf("Status = %q, PR = %q", output.Status, output.FinalizationInfo.PullRequest.URL)
	}
	if len(output.Warnings) == 0 {
		t.Error("expected a warning explaining why no pull request was created")
	}
}

// scriptedChat answers the first request with a tool call that edits a file and
// the second with the final report.
type scriptedChat struct {
	requests []openrouter.ChatRequest
}

func (s *scriptedChat) Chat(_ context.Context, req openrouter.ChatRequest) (*openrouter.ChatResponse, error) {
	s.requests = append(s.requests, req)
	if len(s.requests) == 1 {
		return &openrouter.ChatResponse{Choices: []openrouter.Choice{{Message: openrouter.Message{
			Role: "assistant",
			ToolCalls: []openrouter.ToolCall{{ID: "c1", Type: "function", Function: openrouter.FunctionCall{
				Name:      "replace_in_file",
				Arguments: `{"path":"templates/page.html","old_text":"Old heading","new_text":"New heading"}`,
			}}},
		}}}}, nil
	}
	return &openrouter.ChatResponse{Choices: []openrouter.Choice{{Message: openrouter.Message{
		Role: "assistant", Content: "Updated the heading.",
	}}}}, nil
}

func TestApplySuggestions_EditsRepositoryFromRenderedPrompt(t *testing.T) {
	repo := t.TempDir()
	page := filepath.Join(repo, "templates", "page.html")
	if err := os.MkdirAll(filepath.Dir(page), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(page, []byte("<h1>Old heading</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}

	extraction := &gdocs.ProcessingResult{
		DocumentTitle: "Copy of example.com/page",
		Metadata:      &gdocs.MetadataTable{SuggestedUrl: "example.com/page"},
		GroupedSuggestions: []gdocs.LocationGroupedSuggestions{{
			Location: gdocs.SuggestionLocation{Section: "Body"},
			Suggestions: []gdocs.GroupedActionableSuggestion{{
				ID:     "s1",
				Change: gdocs.SuggestionChange{Type: "replace", OriginalText: "Old heading", NewText: "New heading"},
			}},
		}},
	}

	chat := &scriptedChat{}
	res, err := applySuggestions(context.Background(), chat, repo, extraction, false)
	if err != nil {
		t.Fatalf("applySuggestions: %v", err)
	}

	if data, _ := os.ReadFile(page); string(data) != "<h1>New heading</h1>" {
		t.Errorf("page = %q", data)
	}
	if res.Summary != "Updated the heading." {
		t.Errorf("summary = %q", res.Summary)
	}

	// The task sent to the model carries the instructions and the suggestion data.
	task := chat.requests[0].Messages[1].Content
	for _, want := range []string{"BAU Copy Update Implementation Instructions", "example.com/page", `"new_text": "New heading"`} {
		if !strings.Contains(task, want) {
			t.Errorf("task prompt is missing %q", want)
		}
	}
}

func TestSuggestionsLabel(t *testing.T) {
	tests := []struct {
		name       string
		extraction *gdocs.ProcessingResult
		want       string
	}{
		{"suggested url wins", &gdocs.ProcessingResult{DocumentTitle: "T", Metadata: &gdocs.MetadataTable{SuggestedUrl: " ubuntu.com/x "}}, "ubuntu.com/x"},
		{"falls back to title", &gdocs.ProcessingResult{DocumentTitle: " Title "}, "Title"},
		{"falls back to doc id", &gdocs.ProcessingResult{Metadata: &gdocs.MetadataTable{}}, "doc-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := suggestionsLabel(tt.extraction, "doc-1"); got != tt.want {
				t.Errorf("suggestionsLabel() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestJobKey(t *testing.T) {
	base, err := JobKey("canonical/ubuntu.com", "doc-abc")
	if err != nil {
		t.Fatal(err)
	}

	same := []struct{ name, repo, doc string }{
		{"https repo url", "https://github.com/canonical/ubuntu.com", "doc-abc"},
		{"ssh repo url", "git@github.com:canonical/ubuntu.com.git", "doc-abc"},
		{"repo capitalization", "Canonical/Ubuntu.com", "doc-abc"},
		{"full doc url", "canonical/ubuntu.com", "https://docs.google.com/document/d/doc-abc/edit"},
		{"doc url with ignored params", "canonical/ubuntu.com", "https://docs.google.com/document/d/doc-abc/edit?usp=sharing#heading"},
	}
	for _, tt := range same {
		t.Run("same: "+tt.name, func(t *testing.T) {
			got, err := JobKey(tt.repo, tt.doc)
			if err != nil {
				t.Fatal(err)
			}
			if got != base {
				t.Errorf("JobKey = %q, want %q", got, base)
			}
		})
	}

	different := []struct{ name, repo, doc string }{
		{"other repo", "canonical/other", "doc-abc"},
		{"other doc", "canonical/ubuntu.com", "doc-xyz"},
		{"other tab", "canonical/ubuntu.com", "doc-abc?tab=t.1"},
	}
	for _, tt := range different {
		t.Run("different: "+tt.name, func(t *testing.T) {
			got, err := JobKey(tt.repo, tt.doc)
			if err != nil {
				t.Fatal(err)
			}
			if got == base {
				t.Errorf("JobKey = %q, must differ from the base job", got)
			}
		})
	}

	if _, err := JobKey("not a repo", "doc-abc"); err == nil {
		t.Error("expected an error for an invalid repo")
	}
	if _, err := JobKey("canonical/ubuntu.com", "  "); err == nil {
		t.Error("expected an error for an empty doc ID")
	}
}

func TestJobBranch(t *testing.T) {
	if got := jobBranch("bauer", "abc123"); got != "bauer/doc-suggestions-abc123" {
		t.Errorf("jobBranch = %q", got)
	}
	if got := jobBranch("", "abc123"); got != "bauer/doc-suggestions-abc123" {
		t.Errorf("empty prefix should default to bauer, got %q", got)
	}
}

// stubGitHub replaces the GitHub seams for the duration of a test.
func stubGitHub(t *testing.T, find func(owner, repo, branch string) (*github.OpenPullRequest, error)) {
	t.Helper()
	origAuth, origFind, origAssign := setupGitHubAuth, findOpenPullRequest, addPRAssignees
	setupGitHubAuth = func(string) error { return nil }
	findOpenPullRequest = find
	addPRAssignees = func(string, []string) error { return nil }
	t.Cleanup(func() { setupGitHubAuth, findOpenPullRequest, addPRAssignees = origAuth, origFind, origAssign })
}

func withSuggestions() *orchestrator.OrchestrationResult {
	result := parseResultWith(1)
	result.ExtractionResult = &gdocs.ProcessingResult{
		DocumentTitle: "Doc",
		GroupedSuggestions: []gdocs.LocationGroupedSuggestions{{
			Suggestions: []gdocs.GroupedActionableSuggestion{{ID: "s1"}},
		}},
	}
	return result
}

func TestResolveAssignee(t *testing.T) {
	in := WorkflowInput{AssigneeEmail: "jane@canonical.com"}

	if login, warning := resolveAssignee(context.Background(), in); login != "" || !strings.Contains(warning, "not configured") {
		t.Errorf("without a resolver got %q, %q", login, warning)
	}

	in.ResolveAssignee = func(_ context.Context, email string) (string, error) {
		if email != "jane@canonical.com" {
			t.Errorf("email = %q", email)
		}
		return "janedoe", nil
	}
	if login, warning := resolveAssignee(context.Background(), in); login != "janedoe" || warning != "" {
		t.Errorf("got %q, %q", login, warning)
	}

	in.ResolveAssignee = func(context.Context, string) (string, error) { return "", context.DeadlineExceeded }
	if login, warning := resolveAssignee(context.Background(), in); login != "" || !strings.Contains(warning, "jane@canonical.com") {
		t.Errorf("a failed lookup must yield a warning, got %q, %q", login, warning)
	}
}

func TestExecuteWorkflow_SkipsWhenOpenPullRequestExists(t *testing.T) {
	var gotOwner, gotRepo, gotBranch string
	stubGitHub(t, func(owner, repo, branch string) (*github.OpenPullRequest, error) {
		gotOwner, gotRepo, gotBranch = owner, repo, branch
		return &github.OpenPullRequest{Number: 7, URL: "https://github.com/owner/repo/pull/7", Title: "Apply BAU suggestions"}, nil
	})

	localPath := filepath.Join(t.TempDir(), "clone")
	output, err := ExecuteWorkflow(context.Background(), WorkflowInput{
		DocID:           "doc-123",
		GitHubRepo:      "owner/repo",
		GitHubToken:     "token",
		OpenRouterToken: "test-token",
		BranchPrefix:    "bauer",
		OutputDir:       t.TempDir(),
		LocalRepoPath:   localPath,
	}, &mockOrchestrator{result: withSuggestions()})
	if err != nil {
		t.Fatalf("ExecuteWorkflow: %v", err)
	}

	if output.Status != StatusSkipped {
		t.Errorf("Status = %q, want %q", output.Status, StatusSkipped)
	}
	if output.FinalizationInfo.PullRequest.URL != "https://github.com/owner/repo/pull/7" || output.FinalizationInfo.PullRequest.Number != 7 {
		t.Errorf("existing PR not reported: %+v", output.FinalizationInfo.PullRequest)
	}
	if len(output.Warnings) == 0 || !strings.Contains(output.Warnings[0], "already exists") {
		t.Errorf("warnings = %v", output.Warnings)
	}

	key, _ := JobKey("owner/repo", "doc-123")
	if gotOwner != "owner" || gotRepo != "repo" || gotBranch != "bauer/doc-suggestions-"+key {
		t.Errorf("looked up %s/%s@%s, want owner/repo@bauer/doc-suggestions-%s", gotOwner, gotRepo, gotBranch, key)
	}
	if output.ModelInfo.Model != "" || output.ModelInfo.Turns != 0 {
		t.Errorf("the model must not run when a PR already exists: %+v", output.ModelInfo)
	}
	if _, statErr := os.Stat(localPath); !os.IsNotExist(statErr) {
		t.Errorf("the repository must not be cloned when a PR already exists (stat err: %v)", statErr)
	}
}

func TestExecuteWorkflow_SkippedRunRetriesAssignment(t *testing.T) {
	const prURL = "https://github.com/owner/repo/pull/7"
	stubGitHub(t, func(string, string, string) (*github.OpenPullRequest, error) {
		return &github.OpenPullRequest{Number: 7, URL: prURL, Title: "T"}, nil
	})
	var gotURL string
	var gotUsers []string
	addPRAssignees = func(url string, users []string) error { gotURL, gotUsers = url, users; return nil }

	run := func(resolve func(context.Context, string) (string, error)) *WorkflowOutput {
		output, err := ExecuteWorkflow(context.Background(), WorkflowInput{
			DocID:           "doc-123",
			GitHubRepo:      "owner/repo",
			GitHubToken:     "token",
			OpenRouterToken: "test-token",
			OutputDir:       t.TempDir(),
			LocalRepoPath:   filepath.Join(t.TempDir(), "clone"),
			AssigneeEmail:   "jane@canonical.com",
			ResolveAssignee: resolve,
		}, &mockOrchestrator{result: withSuggestions()})
		if err != nil {
			t.Fatalf("ExecuteWorkflow: %v", err)
		}
		if output.Status != StatusSkipped {
			t.Fatalf("Status = %q, want skipped", output.Status)
		}
		return output
	}

	run(func(context.Context, string) (string, error) { return "janedoe", nil })
	if gotURL != prURL || len(gotUsers) != 1 || gotUsers[0] != "janedoe" {
		t.Errorf("assigned %v on %q, want janedoe on %q", gotUsers, gotURL, prURL)
	}

	t.Run("lookup failure is a warning", func(t *testing.T) {
		gotURL = ""
		out := run(func(context.Context, string) (string, error) { return "", context.DeadlineExceeded })
		if gotURL != "" || len(out.Warnings) != 2 || !strings.Contains(out.Warnings[1], "not assigned") {
			t.Errorf("warnings = %v, assigned on %q", out.Warnings, gotURL)
		}
	})

	t.Run("assignment failure is a warning", func(t *testing.T) {
		addPRAssignees = func(string, []string) error { return context.Canceled }
		out := run(func(context.Context, string) (string, error) { return "janedoe", nil })
		if len(out.Warnings) != 2 || !strings.Contains(out.Warnings[1], "not assigned") {
			t.Errorf("warnings = %v", out.Warnings)
		}
	})
}

func TestExecuteWorkflow_FailsClosedWhenPullRequestLookupFails(t *testing.T) {
	stubGitHub(t, func(string, string, string) (*github.OpenPullRequest, error) {
		return nil, context.DeadlineExceeded
	})

	localPath := filepath.Join(t.TempDir(), "clone")
	output, err := ExecuteWorkflow(context.Background(), WorkflowInput{
		DocID:           "doc-123",
		GitHubRepo:      "owner/repo",
		GitHubToken:     "token",
		OpenRouterToken: "test-token",
		OutputDir:       t.TempDir(),
		LocalRepoPath:   localPath,
	}, &mockOrchestrator{result: withSuggestions()})
	if err == nil {
		t.Fatal("expected an error when the existing-PR check cannot be completed")
	}
	if output.Status != "failed" {
		t.Errorf("Status = %q, want failed", output.Status)
	}
	if _, statErr := os.Stat(localPath); !os.IsNotExist(statErr) {
		t.Error("the repository must not be cloned when the PR check failed")
	}
}

func TestAddDemoLink(t *testing.T) {
	repo := &github.Repository{Owner: "canonical", Name: "canonical.com"}
	newOutput := func() *WorkflowOutput {
		o := &WorkflowOutput{}
		o.FinalizationInfo.PullRequest.URL = "https://github.com/canonical/canonical.com/pull/3153"
		return o
	}
	stubUpdate := func(t *testing.T, fn func(owner, repo string, number int, body string) error) {
		t.Helper()
		orig := updatePRBody
		updatePRBody = fn
		t.Cleanup(func() { updatePRBody = orig })
	}

	t.Run("reads the PR number and links the demo and the exact page", func(t *testing.T) {
		var gotOwner, gotRepo, gotBody string
		var gotNumber int
		stubUpdate(t, func(owner, repo string, number int, body string) error {
			gotOwner, gotRepo, gotNumber, gotBody = owner, repo, number, body
			return nil
		})

		out := newOutput()
		report := "## Done\n- x\n## QA\n- Open {{demo}}/solutions/open-source-security and check the hero."
		addDemoLink(out, repo, "canonical.com/solutions/open-source-security", "# Summary", "m", report)

		const base = "https://canonical-com-3153.demos.haus"
		if gotOwner != "canonical" || gotRepo != "canonical.com" || gotNumber != 3153 {
			t.Errorf("updated %s/%s#%d", gotOwner, gotRepo, gotNumber)
		}
		for _, want := range []string{
			"# Summary",
			"- Open the [DEMO](" + base + "/)",
			"- Run the site using the command `dotrun`",
			"- Open " + base + "/solutions/open-source-security and check the hero.",
		} {
			if !strings.Contains(gotBody, want) {
				t.Errorf("body is missing %q:\n%s", want, gotBody)
			}
		}
		if strings.Contains(gotBody, "{{demo}}") || strings.Contains(gotBody, "__DEMO_URL__") {
			t.Errorf("placeholder left in body:\n%s", gotBody)
		}
		if out.FinalizationInfo.DemoURL != base || out.FinalizationInfo.PullRequest.Number != 3153 || len(out.Warnings) != 0 {
			t.Errorf("output = %+v, warnings = %v", out.FinalizationInfo, out.Warnings)
		}
	})

	t.Run("update failure is a warning, not a failure", func(t *testing.T) {
		stubUpdate(t, func(string, string, int, string) error { return context.DeadlineExceeded })

		out := newOutput()
		addDemoLink(out, repo, "canonical.com/a", "# S", "m", "")
		if out.FinalizationInfo.DemoURL != "" || len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "demo link failed") {
			t.Errorf("output = %+v, warnings = %v", out.FinalizationInfo, out.Warnings)
		}
		if out.FinalizationInfo.PullRequest.URL == "" {
			t.Error("the PR URL must be kept")
		}
	})

	t.Run("unparsable PR URL warns and leaves the PR alone", func(t *testing.T) {
		stubUpdate(t, func(string, string, int, string) error { t.Error("PR body must not be updated"); return nil })

		out := &WorkflowOutput{}
		out.FinalizationInfo.PullRequest.URL = "not-a-pr-url"
		addDemoLink(out, repo, "canonical.com/a", "# S", "m", "")
		if len(out.Warnings) != 1 {
			t.Errorf("warnings = %v", out.Warnings)
		}
	})
}
