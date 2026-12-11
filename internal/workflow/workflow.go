package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bauer/internal/agent"
	"bauer/internal/config"
	"bauer/internal/gdocs"
	"bauer/internal/github"
	"bauer/internal/openrouter"
	"bauer/internal/orchestrator"
	"bauer/internal/prompt"
)

// agentTimeout bounds how long the model may spend applying suggestions.
const agentTimeout = 20 * time.Minute

// StatusSkipped is the workflow status when an open pull request already exists
// for the job, so no new run was started.
const StatusSkipped = "skipped"

// Seams for tests; they must not be reassigned in production code.
var (
	setupGitHubAuth     = github.SetupGitHubAuth
	findOpenPullRequest = github.FindOpenPullRequest
	updatePRBody        = github.UpdatePRBody
	addPRAssignees      = github.AddPRAssignees
)

// JobKey returns a stable identifier for "apply this document tab to this
// repository". Equivalent spellings of the same job (bare doc ID or full URL,
// any capitalization of the repository) map to the same key.
func JobKey(githubRepo, docID string) (string, error) {
	repo, err := github.ParseGitHubRepo(githubRepo)
	if err != nil {
		return "", err
	}
	id, tab := gdocs.ParseDocIDAndTab(docID)
	id = strings.TrimSpace(id)
	if id == "" {
		return "", errors.New("document ID is empty")
	}
	sum := sha256.Sum256([]byte(strings.ToLower(repo.Owner+"/"+repo.Name) + "\n" + id + "\n" + tab))
	return hex.EncodeToString(sum[:])[:12], nil
}

// jobBranch is the deterministic branch a job pushes to. The prefix is only a
// namespace; the key is what makes the job unique.
func jobBranch(prefix, jobKey string) string {
	if prefix == "" {
		prefix = "bauer"
	}
	return fmt.Sprintf("%s/doc-suggestions-%s", prefix, jobKey)
}

// WorkflowInput represents the input for a complete workflow execution
type WorkflowInput struct {
	// GitHub configuration
	GitHubRepo   string
	GitHubToken  string
	BranchPrefix string

	// Bauer configuration
	DocID string
	// CredentialsJSON holds the raw service account JSON assembled from the
	// environment. It is used directly to authenticate against Google APIs.
	CredentialsJSON []byte
	PageRefresh     bool
	OutputDir       string
	ParseOnly       bool // Parse document to JSON only.

	// OpenRouter configuration. The token is required unless ParseOnly is set;
	// the model defaults to openrouter.DefaultModel when empty.
	OpenRouterToken string
	OpenRouterModel string

	// Local repository path
	LocalRepoPath string

	// AssigneeEmail is the email of the person the pull request is assigned to
	// (the Jira ticket's assignee). Optional.
	AssigneeEmail string
	// ResolveAssignee maps AssigneeEmail to a GitHub username. When nil, the
	// assignee cannot be resolved and the pull request is left unassigned.
	ResolveAssignee func(ctx context.Context, email string) (string, error)

	// JiraURL links the Jira ticket in the pull request description. Optional.
	JiraURL string
}

// WorkflowOutput represents the complete workflow execution result
type WorkflowOutput struct {
	// GitHub Setup
	RepositoryInfo struct {
		Owner         string
		Repo          string
		LocalPath     string
		BranchName    string
		DefaultBranch string
		CurrentBranch string
	} `json:"repository_info"`

	// Bauer Processing
	BauerResult struct {
		ExtractionDuration time.Duration `json:"extraction_duration"`
		PlanDuration       time.Duration `json:"plan_duration"`
		TotalSuggestions   int           `json:"total_suggestions"`
	} `json:"bauer_result"`

	// Model run
	ModelInfo struct {
		Model            string
		Turns            int
		ToolCalls        int
		PromptTokens     int
		CompletionTokens int
		CostUSD          float64
		Summary          string
	} `json:"model_info"`

	// GitHub Finalization
	FinalizationInfo struct {
		CommitMessage string
		BranchPushed  bool
		PullRequest   struct {
			URL    string
			Number int
			Title  string
		}
		DemoURL string // base URL of the PR's demo instance
	} `json:"finalization_info"`

	// Parse-only output
	OutputFile string `json:"output_file,omitempty"` // Path to generated JSON for parse-only mode

	// Overall
	Status        string        `json:"status"` // "success", "partial", "failed"
	StartTime     time.Time     `json:"start_time"`
	EndTime       time.Time     `json:"end_time"`
	TotalDuration time.Duration `json:"total_duration"`
	Errors        []string      `json:"errors"`
	Warnings      []string      `json:"warnings"`
}

// ExecuteWorkflow orchestrates a parse-first flow:
//  1. Parse Google Doc and write bauer-parse-result.json
//  2. If ParseOnly is false, clone the target repository, let an OpenRouter
//     model apply the suggestions directly to the checkout, then commit, push
//     and open a pull request.
func ExecuteWorkflow(ctx context.Context, input WorkflowInput, orch orchestrator.Orchestrator) (*WorkflowOutput, error) {
	output := &WorkflowOutput{
		Status:    "pending",
		StartTime: time.Now(),
		Errors:    []string{},
		Warnings:  []string{},
	}

	logger := slog.Default()

	if !input.ParseOnly && input.OpenRouterToken == "" {
		return output.fail(errors.New("OpenRouter token is not configured"), "model provider not configured")
	}

	logger.Info("workflow: parse phase")

	bauerCfg := &config.Config{
		DocID:           input.DocID,
		CredentialsJSON: input.CredentialsJSON,
		PageRefresh:     input.PageRefresh,
		OutputDir:       input.OutputDir,
		TargetRepo:      ".",
		ParseOnly:       true,
	}

	bauerCfg.ApplyDefaults()
	input.OutputDir = bauerCfg.OutputDir

	bauerResult, err := orch.Execute(ctx, bauerCfg)
	if err != nil {
		output.Status = "failed"
		output.Errors = append(output.Errors, fmt.Sprintf("Bauer parsing error: %v", err))
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, err
	}

	if bauerResult != nil {
		output.BauerResult.ExtractionDuration = bauerResult.ExtractionDuration
		output.BauerResult.PlanDuration = 0
		if bauerResult.ParseResult != nil {
			output.BauerResult.TotalSuggestions = len(bauerResult.ParseResult.ActionableSuggestions)
		}
	}

	absOutputDir, err := filepath.Abs(input.OutputDir)
	if err != nil {
		output.Status = "failed"
		output.Errors = append(output.Errors, fmt.Sprintf("failed to resolve output directory path: %v", err))
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, err
	}

	if err := os.MkdirAll(absOutputDir, 0755); err != nil {
		output.Status = "failed"
		output.Errors = append(output.Errors, fmt.Sprintf("failed to create output directory: %v", err))
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, err
	}

	outputPath := filepath.Join(absOutputDir, "bauer-parse-result.json")
	if bauerResult != nil && bauerResult.ParseResult != nil {
		parseResultJSON, err := json.MarshalIndent(bauerResult.ParseResult.Trim(), "", "  ")
		if err != nil {
			output.Status = "failed"
			output.Errors = append(output.Errors, fmt.Sprintf("failed to marshal parse result: %v", err))
			output.EndTime = time.Now()
			output.TotalDuration = output.EndTime.Sub(output.StartTime)
			return output, err
		}

		if err := os.WriteFile(outputPath, parseResultJSON, 0644); err != nil {
			output.Status = "failed"
			output.Errors = append(output.Errors, fmt.Sprintf("failed to write parse result file: %v", err))
			output.EndTime = time.Now()
			output.TotalDuration = output.EndTime.Sub(output.StartTime)
			return output, err
		}
	}

	if _, err := os.Stat(outputPath); err != nil {
		output.Status = "failed"
		output.Errors = append(output.Errors, fmt.Sprintf("parse result file was not created at expected location: %s: %v", outputPath, err))
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, err
	}

	output.OutputFile = outputPath

	if input.ParseOnly {
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		output.Status = "success"
		logger.Info("workflow: parse-only mode complete", "output_file", output.OutputFile)
		return output, nil
	}

	if bauerResult == nil || bauerResult.ExtractionResult == nil {
		return output.fail(errors.New("extraction result is unavailable"), "no extraction result to apply")
	}
	extraction := bauerResult.ExtractionResult
	if len(extraction.GroupedSuggestions) == 0 {
		output.Warnings = append(output.Warnings, "document contains no suggestions; nothing to apply, no pull request created")
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		output.Status = "success"
		return output, nil
	}

	repo, err := github.ParseGitHubRepo(input.GitHubRepo)
	if err != nil {
		output.Status = "failed"
		output.Errors = append(output.Errors, fmt.Sprintf("invalid github repo: %v", err))
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, err
	}

	token := input.GitHubToken
	if token == "" {
		token, err = github.GetGitHubToken()
		if err != nil {
			output.Status = "failed"
			output.Errors = append(output.Errors, fmt.Sprintf("failed to get github token: %v", err))
			output.EndTime = time.Now()
			output.TotalDuration = output.EndTime.Sub(output.StartTime)
			return output, err
		}
	}

	if err := setupGitHubAuth(token); err != nil {
		output.Status = "failed"
		output.Errors = append(output.Errors, fmt.Sprintf("failed to setup github auth: %v", err))
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, err
	}

	// Idempotency: if this job already has an open pull request awaiting review,
	// do nothing. This runs before the repository is cloned and before any model
	// call, so a repeated trigger costs nothing. Fail closed on lookup errors
	// rather than risk a duplicate PR.
	jobKey, err := JobKey(input.GitHubRepo, input.DocID)
	if err != nil {
		return output.fail(err, "failed to derive job identity")
	}
	branchName := jobBranch(input.BranchPrefix, jobKey)
	existing, err := findOpenPullRequest(repo.Owner, repo.Name, branchName)
	if err != nil {
		return output.fail(err, "failed to check for an existing pull request")
	}
	if existing != nil {
		logger.Info("workflow: open pull request already exists, skipping", "pull_request_url", existing.URL, "branch", branchName)
		output.Status = StatusSkipped
		output.RepositoryInfo.Owner = repo.Owner
		output.RepositoryInfo.Repo = repo.Name
		output.RepositoryInfo.BranchName = branchName
		output.FinalizationInfo.PullRequest.URL = existing.URL
		output.FinalizationInfo.PullRequest.Number = existing.Number
		output.FinalizationInfo.PullRequest.Title = existing.Title
		output.Warnings = append(output.Warnings, fmt.Sprintf("an open pull request already exists for this document (%s); no new run was started", existing.URL))

		// Retry the assignment, so a request that failed to assign the first
		// time (or lacked an assignee) can be repaired by sending it again.
		// Adding an assignee that is already assigned is a no-op.
		if input.AssigneeEmail != "" {
			if login, warning := resolveAssignee(ctx, input); warning != "" {
				output.Warnings = append(output.Warnings, warning)
			} else if err := addPRAssignees(existing.URL, []string{login}); err != nil {
				output.Warnings = append(output.Warnings, fmt.Sprintf("pull request not assigned: %v", err))
			}
		}
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, nil
	}

	setupInput := github.GitHubSetupInput{
		GitHubRepo:    input.GitHubRepo,
		GitHubToken:   token,
		BranchPrefix:  input.BranchPrefix,
		LocalRepoPath: input.LocalRepoPath,
		BranchName:    branchName,
	}
	setupOutput, err := github.SetupGitHubPhase(setupInput)
	if err != nil {
		output.Status = "failed"
		output.Errors = append(output.Errors, fmt.Sprintf("failed to prepare repository branch: %v", err))
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		return output, err
	}

	output.RepositoryInfo.Owner = setupOutput.Repo.Owner
	output.RepositoryInfo.Repo = setupOutput.Repo.Name
	output.RepositoryInfo.LocalPath = setupOutput.LocalPath
	output.RepositoryInfo.BranchName = setupOutput.BranchName
	output.RepositoryInfo.DefaultBranch = setupOutput.DefaultBranch
	output.RepositoryInfo.CurrentBranch = setupOutput.CurrentBranch

	repoDir := setupOutput.LocalPath

	client, err := openrouter.NewClient(openrouter.Config{
		APIKey: input.OpenRouterToken,
		Model:  input.OpenRouterModel,
	})
	if err != nil {
		return output.fail(err, "failed to create OpenRouter client")
	}
	output.ModelInfo.Model = client.Model()

	logger.Info("workflow: applying suggestions with model",
		"model", client.Model(),
		"locations", len(extraction.GroupedSuggestions),
		"branch", setupOutput.BranchName,
	)
	agentResult, err := applySuggestions(ctx, client, repoDir, extraction, input.PageRefresh)
	if agentResult != nil {
		output.ModelInfo.Turns = agentResult.Turns
		output.ModelInfo.ToolCalls = agentResult.ToolCalls
		output.ModelInfo.PromptTokens = agentResult.Usage.PromptTokens
		output.ModelInfo.CompletionTokens = agentResult.Usage.CompletionTokens
		output.ModelInfo.CostUSD = agentResult.Usage.Cost
		output.ModelInfo.Summary = agentResult.Summary
	}
	if err != nil {
		// Partial edits are discarded with the clone; nothing has been pushed.
		return output.fail(err, "model failed to apply suggestions")
	}
	logger.Info("workflow: model finished",
		"turns", agentResult.Turns,
		"tool_calls", agentResult.ToolCalls,
		"total_tokens", agentResult.Usage.TotalTokens,
		"cost_usd", agentResult.Usage.Cost,
	)

	changes, err := github.GetStatus(repoDir)
	if err != nil {
		return output.fail(err, "failed to inspect changes made by the model")
	}
	if strings.TrimSpace(changes) == "" {
		output.Warnings = append(output.Warnings, "the model finished without changing any files; no pull request created")
		output.EndTime = time.Now()
		output.TotalDuration = output.EndTime.Sub(output.StartTime)
		output.Status = "partial"
		return output, nil
	}

	label := suggestionsLabel(extraction, input.DocID)
	commitMessage := fmt.Sprintf("Apply BAU suggestions for %s", label)
	prTitle := commitMessage
	summary := prompt.AddJiraTicket(prompt.BuildPRDescription(extraction, input.PageRefresh), input.JiraURL)
	// The demo URL contains the PR number, so it is added after the PR exists.
	prBody := prompt.AppendModelReport(summary, client.Model(), agentResult.Summary, "", "")

	var assignees []string
	if input.AssigneeEmail != "" {
		login, warning := resolveAssignee(ctx, input)
		if warning != "" {
			output.Warnings = append(output.Warnings, warning)
		} else {
			assignees = []string{login}
		}
	}

	finalized, err := github.FinalizeGitHubPhase(github.GitHubFinalizationInput{
		LocalRepoPath: repoDir,
		BranchName:    setupOutput.BranchName,
		DefaultBranch: setupOutput.DefaultBranch,
		Owner:         repo.Owner,
		Repo:          repo.Name,
		CommitMessage: commitMessage,
		PRTitle:       prTitle,
		PRBody:        prBody,
		Assignees:     assignees,
	})
	if err != nil {
		return output.fail(err, "failed to finalize changes")
	}
	output.FinalizationInfo.CommitMessage = finalized.CommitMessage
	output.FinalizationInfo.BranchPushed = finalized.BranchPushed
	output.Warnings = append(output.Warnings, finalized.Warnings...)
	if finalized.PullRequest.URL == "" {
		return output.fail(errors.New(strings.Join(finalized.Errors, "; ")), "failed to create pull request")
	}
	output.FinalizationInfo.PullRequest.URL = finalized.PullRequest.URL
	output.FinalizationInfo.PullRequest.Title = finalized.PullRequest.Title

	suggestedURL := ""
	if extraction.Metadata != nil {
		suggestedURL = extraction.Metadata.SuggestedUrl
	}
	addDemoLink(output, repo, suggestedURL, summary, client.Model(), agentResult.Summary)

	output.EndTime = time.Now()
	output.TotalDuration = output.EndTime.Sub(output.StartTime)
	output.Status = "success"

	logger.Info("workflow: model-applied pull request created",
		"output_file", output.OutputFile,
		"pull_request_url", output.FinalizationInfo.PullRequest.URL,
		"branch", output.RepositoryInfo.BranchName,
	)

	return output, nil
}

// addDemoLink rewrites the PR body so its QA section points at the PR's demo
// instance. The demo URL contains the PR number, so this can only run once the
// PR exists. A failure is recorded as a warning rather than an error: the PR is
// already open and still useful without the link.
func addDemoLink(output *WorkflowOutput, repo *github.Repository, suggestedURL, summary, model, report string) {
	number, err := github.PullRequestNumber(output.FinalizationInfo.PullRequest.URL)
	if err != nil {
		output.Warnings = append(output.Warnings, fmt.Sprintf("could not determine the pull request number: %v", err))
		return
	}
	output.FinalizationInfo.PullRequest.Number = number

	demoBase := prompt.DemoBaseURL(repo.Name, number)
	if demoBase == "" {
		return
	}
	body := prompt.AppendModelReport(summary, model, report, demoBase, prompt.PagePath(suggestedURL))
	if err := updatePRBody(repo.Owner, repo.Name, number, body); err != nil {
		output.Warnings = append(output.Warnings, fmt.Sprintf("pull request opened, but adding the demo link failed: %v", err))
		return
	}
	output.FinalizationInfo.DemoURL = demoBase
}

// applySuggestions asks the model to apply the extracted suggestions to the
// repository checked out at repoDir, editing the files in place.
func applySuggestions(ctx context.Context, chat agent.ChatClient, repoDir string, extraction *gdocs.ProcessingResult, pageRefresh bool) (*agent.Result, error) {
	engine, err := prompt.NewEngine(pageRefresh)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize prompt engine: %w", err)
	}
	task, err := engine.RenderForResult(extraction)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, agentTimeout)
	defer cancel()
	return agent.Run(ctx, agent.Config{Client: chat, RepoDir: repoDir}, task)
}

// resolveAssignee turns the requested assignee email into a GitHub username.
// Assigning is best-effort, so a failure is returned as a warning instead of an
// error and the pull request is still opened.
func resolveAssignee(ctx context.Context, input WorkflowInput) (login, warning string) {
	if input.ResolveAssignee == nil {
		return "", fmt.Sprintf("pull request not assigned: directory-api is not configured, cannot look up %s", input.AssigneeEmail)
	}
	login, err := input.ResolveAssignee(ctx, input.AssigneeEmail)
	if err != nil {
		return "", fmt.Sprintf("pull request not assigned: could not resolve %s to a GitHub user: %v", input.AssigneeEmail, err)
	}
	return login, ""
}

// suggestionsLabel names what the suggestions are for, preferring the page URL
// from the document metadata.
func suggestionsLabel(extraction *gdocs.ProcessingResult, docID string) string {
	if extraction.Metadata != nil && strings.TrimSpace(extraction.Metadata.SuggestedUrl) != "" {
		return strings.TrimSpace(extraction.Metadata.SuggestedUrl)
	}
	if strings.TrimSpace(extraction.DocumentTitle) != "" {
		return strings.TrimSpace(extraction.DocumentTitle)
	}
	return docID
}

// fail records err on the output and returns it wrapped with msg.
func (o *WorkflowOutput) fail(err error, msg string) (*WorkflowOutput, error) {
	o.Status = "failed"
	o.Errors = append(o.Errors, fmt.Sprintf("%s: %v", msg, err))
	o.EndTime = time.Now()
	o.TotalDuration = o.EndTime.Sub(o.StartTime)
	return o, fmt.Errorf("%s: %w", msg, err)
}
