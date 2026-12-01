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
