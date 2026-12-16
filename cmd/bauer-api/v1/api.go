package v1

import (
	"bauer/cmd/bauer-api/models/v1"
	"bauer/cmd/bauer-api/types"
	"bauer/internal/github"
	"bauer/internal/workflow"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
)

// WorkflowPost handles requests to trigger the PR-creation workflow on a target
// repository. It extracts suggestions from a Google Doc, has an OpenRouter model
// apply them directly to a checkout of the repository, and opens a pull request
// with the result.
//
// Secrets are never read from the request body: the service account credentials
// and the OpenRouter token come from the server configuration and the GitHub
// token is resolved from the process environment / gh CLI.
func WorkflowPost(rc types.RouteConfig) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		requestID, ok := r.Context().Value("requestID").(string)
		if !ok || requestID == "" {
			if err := types.InternalError(fmt.Errorf("missing request ID")).Render(w, r); err != nil {
				slog.Error("error writing response", "error", err.Error())
			}
			return
		}

		payload, err := getWorkflowFromRequest(w, r, requestID)
		if err != nil {
			return
		}

		if payload.DocID == "" {
			if err := types.BadRequest(fmt.Errorf("doc_id is required")).Render(w, r); err != nil {
				slog.Error("error writing response", "error", err.Error(), "requestID", requestID)
			}
			return
		}
		if payload.GitHubRepo == "" {
			if err := types.BadRequest(fmt.Errorf("github_repo is required")).Render(w, r); err != nil {
				slog.Error("error writing response", "error", err.Error(), "requestID", requestID)
			}
			return
		}

		jiraURL, err := validateJiraURL(payload.JiraURL)
		if err != nil {
			if renderErr := types.BadRequest(err).Render(w, r); renderErr != nil {
				slog.Error("error writing response", "error", renderErr.Error(), "requestID", requestID)
			}
			return
		}

		// Resolve the GitHub token server-side; it is never accepted in the body.
		// Parse-only mode never touches GitHub or the model, so no tokens are required.
		var token string
		if !payload.ParseOnly {
			if rc.APIConfig.OpenRouterToken == "" {
				slog.Error("openrouter token is not configured", "requestID", requestID)
				if err := types.InternalError(fmt.Errorf("model provider not configured")).Render(w, r); err != nil {
					slog.Error("error writing response", "error", err.Error(), "requestID", requestID)
				}
				return
			}

			token, err = github.GetGitHubToken()
			if err != nil {
				slog.Error("failed to resolve github token", "error", err.Error(), "requestID", requestID)
				if err := types.InternalError(fmt.Errorf("github authentication not configured")).Render(w, r); err != nil {
					slog.Error("error writing response", "error", err.Error(), "requestID", requestID)
				}
				return
			}
		}

		branchPrefix := payload.BranchPrefix
		if branchPrefix == "" {
			branchPrefix = "bauer"
		}

		input := workflow.WorkflowInput{
			GitHubRepo:      payload.GitHubRepo,
			GitHubToken:     token,
			OpenRouterToken: rc.APIConfig.OpenRouterToken,
			OpenRouterModel: rc.APIConfig.OpenRouterModel,
			BranchPrefix:    branchPrefix,
			DocID:           payload.DocID,
			CredentialsJSON: rc.APIConfig.CredentialsJSON,
			PageRefresh:     payload.PageRefresh,
			OutputDir:       fmt.Sprintf("%s/%s", rc.APIConfig.BaseOutputDir, requestID),
			ParseOnly:       payload.ParseOnly,
			LocalRepoPath:   fmt.Sprintf("/tmp/bauer-workflow-%s", requestID),
			AssigneeEmail:   strings.TrimSpace(payload.AssigneeEmail),
			JiraURL:         jiraURL,
		}
		if rc.APIConfig.Directory != nil {
			input.ResolveAssignee = rc.APIConfig.Directory.GitHubUsername
		}

		slog.Info("workflow request received",
			"requestID", requestID,
			"github_repo", payload.GitHubRepo,
			"doc_id", payload.DocID,
			"assignee_email", input.AssigneeEmail,
			"jira_url", input.JiraURL,
		)

		// Reject a duplicate while the same job is already running. Parse-only
		// requests have no side effects, and an unparsable repo/doc is left for
		// the workflow to report.
		if !payload.ParseOnly {
			if jobKey, keyErr := workflow.JobKey(payload.GitHubRepo, payload.DocID); keyErr == nil {
				release, started := inflight.start(jobKey)
				if !started {
					slog.Warn("duplicate workflow request rejected", "requestID", requestID, "job", jobKey)
					resp := &types.WorkflowResponse{
						Code:   http.StatusConflict,
						Status: "in_progress",
						Error:  "an identical job is already running for this repository and document",
					}
					if err := resp.Render(w, r); err != nil {
						slog.Error("error writing response", "error", err.Error(), "requestID", requestID)
					}
					return
				}
				defer release()
			}
		}

		// The local clone is only needed for the duration of the workflow.
		defer func() {
			slog.Info("cleaning up local repository", "local_path", input.LocalRepoPath, "for requestID", requestID)
			if err := github.RemoveLocalRepo(input.LocalRepoPath); err != nil {
				slog.Error("failed to cleanup local repository", "error", err.Error(), "requestID", requestID)
			}
		}()

		// Detach from the request so a client/ingress timeout doesn't abort the run
		ctx := context.WithoutCancel(r.Context())

		out, err := workflow.ExecuteWorkflow(ctx, input, rc.Orchestrator)
		if err != nil {
			slog.Error("workflow execution failed", "error", err.Error(), "requestID", requestID)
			resp := &types.WorkflowResponse{
				Code:     http.StatusInternalServerError,
				Status:   "failed",
				Warnings: out.Warnings,
				Error:    err.Error(),
			}
			if renderErr := resp.Render(w, r); renderErr != nil {
				slog.Error("error writing response", "error", renderErr.Error(), "requestID", requestID)
			}
			return
		}

		slog.Info("workflow executed successfully",
			"requestID", requestID,
			"status", out.Status,
			"pull_request_url", out.FinalizationInfo.PullRequest.URL,
			"branch", out.RepositoryInfo.BranchName,
		)

		// 201 when something was created (a PR, or the parse result in parse-only
		// mode); 200 when nothing new was created: the run found nothing to
		// change, or an open PR already existed and the run was skipped.
		code := http.StatusCreated
		if !payload.ParseOnly && (out.FinalizationInfo.PullRequest.URL == "" || out.Status == workflow.StatusSkipped) {
			code = http.StatusOK
		}
		resp := &types.WorkflowResponse{
			Code:           code,
			Status:         out.Status,
			PullRequestURL: out.FinalizationInfo.PullRequest.URL,
			Branch:         out.RepositoryInfo.BranchName,
			Warnings:       out.Warnings,
		}
		if err := resp.Render(w, r); err != nil {
			slog.Error("error writing response", "error", err.Error(), "requestID", requestID)
		}
	}
}

// validateJiraURL accepts an empty value or an absolute http(s) URL, so free
// text cannot be injected into the pull request description.
func validateJiraURL(raw string) (string, error) {
	return validateHTTPURL(raw, "jira_url")
}

// validateHTTPURL accepts an empty value or an absolute http(s) URL without
// whitespace, so free text cannot be injected into text built around it.
func validateHTTPURL(raw, field string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.ContainsAny(raw, " \t\r\n") {
		return "", fmt.Errorf("%s must be an http(s) URL", field)
	}
	return raw, nil
}

// maxBodyBytes caps a request body; every endpoint takes a small JSON object.
const maxBodyBytes = 1 << 20

func getWorkflowFromRequest(w http.ResponseWriter, r *http.Request, requestID string) (*models.WorkflowPost, error) {
	payload := models.WorkflowPost{}
	if err := decodeJSONBody(w, r, requestID, &payload); err != nil {
		return nil, err
	}
	return &payload, nil
}

// decodeJSONBody strictly decodes the request body into dst (unknown fields are
// rejected). On failure it renders a 400 response and returns the error.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, requestID string, dst any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		slog.Error("failed to decode request body", "error", err.Error(), "requestID", requestID)
		if renderErr := types.BadRequest(fmt.Errorf("invalid request body: %w", err)).Render(w, r); renderErr != nil {
			slog.Error("error writing response", "error", renderErr.Error(), "requestID", requestID)
		}
		return err
	}
	return nil
}

// GetHealth returns the liveness status of the API.
func GetHealth(w http.ResponseWriter, r *http.Request) {
	if err := types.Success().Render(w, r); err != nil {
		slog.Error("error writing response", "error", err.Error())
	}
}
