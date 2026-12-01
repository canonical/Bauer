package github

import (
	"bauer/internal/env"
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os/exec"
	"strconv"
	"strings"
)

// CreatePROptions holds options for creating a pull request
type CreatePROptions struct {
	Title      string
	Body       string
	BaseBranch string
	HeadBranch string
	Draft      bool
	Labels     []string
	Assignees  []string
	Reviewers  []string
}

// CreatePR creates a pull request using gh CLI
// Requires: gh CLI installed and authenticated
func CreatePR(owner, repo string, opts CreatePROptions) (string, error) {
	if opts.Title == "" {
		return "", fmt.Errorf("PR title is required")
	}

	if opts.HeadBranch == "" {
		return "", fmt.Errorf("head branch is required")
	}

	// Default to main or master if not specified
	if opts.BaseBranch == "" {
		opts.BaseBranch = "main"
	}

	args := []string{
		"pr", "create",
		"--repo", fmt.Sprintf("%s/%s", owner, repo),
		"--head", opts.HeadBranch,
		"--base", opts.BaseBranch,
		"--title", opts.Title,
	}

	if opts.Body != "" {
		args = append(args, "--body", opts.Body)
	}

	if opts.Draft {
		args = append(args, "--draft")
	}

	for _, label := range opts.Labels {
		args = append(args, "--label", label)
	}

	for _, assignee := range opts.Assignees {
		args = append(args, "--assignee", assignee)
	}

	for _, reviewer := range opts.Reviewers {
		args = append(args, "--reviewer", reviewer)
	}

	cmd := ghCommand(args...)

	// Log token availability for debugging
	logger := slog.Default()
	ghToken := env.GetGoEnv("GH_TOKEN")
	if ghToken == "" {
		ghToken = env.GetGoEnv("GITHUB_TOKEN")
	}
	if ghToken == "" {
		logger.Warn("No GH_TOKEN or GITHUB_TOKEN environment variable set for PR creation")
	} else {
		logger.Debug("GH_TOKEN is set for PR creation", "token_prefix", ghToken[:10])
	}

	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to create PR: %w, output: %s", err, output)
	}

	// Extract PR URL from output
	// Output may contain warnings, so look for the URL pattern
	outputStr := string(output)
	lines := strings.Split(outputStr, "\n")
	var prURL string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "https://github.com/") {
			prURL = trimmed
			break
		}
	}

	if prURL == "" {
		return "", fmt.Errorf("could not extract PR URL from output: %s", outputStr)
	}

	return prURL, nil
}

// AddPRAssignees assigns users to an existing pull request, identified by its URL.
// It uses the REST API through gh rather than "gh pr edit", which fails on some
// gh versions because it queries the deprecated Projects (classic) API.
func AddPRAssignees(prURL string, assignees []string) error {
	if len(assignees) == 0 {
		return nil
	}
	owner, repo, number, err := parsePRURL(prURL)
	if err != nil {
		return err
	}
	args := []string{"api", "--method", "POST", fmt.Sprintf("repos/%s/%s/issues/%s/assignees", owner, repo, number)}
	for _, a := range assignees {
		args = append(args, "-f", "assignees[]="+a)
	}
	if output, err := ghCommand(args...).CombinedOutput(); err != nil {
		return fmt.Errorf("failed to assign %s: %w, output: %s", strings.Join(assignees, ","), err, strings.TrimSpace(string(output)))
	}
	return nil
}

// PullRequestNumber extracts the number from a pull request URL such as
// https://github.com/owner/repo/pull/123.
func PullRequestNumber(prURL string) (int, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(prURL), "/")
	n, err := strconv.Atoi(trimmed[strings.LastIndex(trimmed, "/")+1:])
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid pull request URL: %q", prURL)
	}
	return n, nil
}

// UpdatePRBody replaces the body of an existing pull request.
//
// It uses the REST API rather than "gh pr edit": that command runs a GraphQL
// query which also reads org teams, projects and reviewers, and fails with
// tokens that only have the "repo" scope.
func UpdatePRBody(owner, repo string, number int, body string) error {
	if number <= 0 {
		return fmt.Errorf("pull request number is required")
	}
	payload, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return fmt.Errorf("failed to encode PR body: %w", err)
	}
	cmd := ghCommand("api", "--method", "PATCH",
		fmt.Sprintf("repos/%s/%s/pulls/%d", owner, repo, number),
		"--input", "-",
	)
	cmd.Stdin = bytes.NewReader(payload)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to update PR #%d body: %w, output: %s", number, err, output)
	}
	return nil
}

// parsePRURL splits https://github.com/<owner>/<repo>/pull/<number>.
func parsePRURL(prURL string) (owner, repo, number string, err error) {
	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(prURL), "https://github.com/"), "/")
	if len(parts) < 4 || parts[2] != "pull" || parts[0] == "" || parts[1] == "" || parts[3] == "" {
		return "", "", "", fmt.Errorf("unrecognized pull request URL %q", prURL)
	}
	return parts[0], parts[1], parts[3], nil
}

// GetPRURL constructs a PR URL from repo and PR number
func GetPRURL(owner, repo, prNumber string) string {
	return fmt.Sprintf("https://github.com/%s/%s/pull/%s", owner, repo, prNumber)
}

// PRStatus describes the status of a pull request
type PRStatus struct {
	Number int
	State  string // "OPEN", "CLOSED", "MERGED"
	Title  string
	URL    string
}

// GetPRInfo retrieves information about a pull request
func GetPRInfo(owner, repo, branchName string) (*PRStatus, error) {
	cmd := ghCommand("pr", "list",
		"--repo", fmt.Sprintf("%s/%s", owner, repo),
		"--head", branchName,
		"--json", "number,state,title,url",
		"--limit", "1",
	)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to get PR info: %w", err)
	}

	outputStr := strings.TrimSpace(string(output))
	if outputStr == "" {
		return nil, fmt.Errorf("no PR found for branch %s", branchName)
	}

	// Simple parsing (in production, would use JSON unmarshaling)
	// TODO: In production, would use JSON unmarshaling. For now, we just return success
	return &PRStatus{
		State: "OPEN",
		URL:   fmt.Sprintf("https://github.com/%s/%s/pulls?head=%s", owner, repo, branchName),
	}, nil
}

// BranchStatus describes the status of a branch
type BranchStatus struct {
	Name           string
	Exists         bool
	Ahead          int
	Behind         int
	HasUnpushed    bool
	HasUncommitted bool
}

// GetBranchStatus checks the status of a branch
func GetBranchStatus(localPath, branchName string) (*BranchStatus, error) {
	status := &BranchStatus{
		Name:   branchName,
		Exists: true,
	}

	// Check if branch exists locally
	cmd := exec.Command("git", "rev-parse", "--verify", branchName)
	cmd.Dir = localPath
	if err := cmd.Run(); err != nil {
		status.Exists = false
		return status, nil
	}

	// Check for uncommitted changes
	statusOutput, err := GetStatus(localPath)
	if err != nil {
		return nil, err
	}
	status.HasUncommitted = strings.TrimSpace(statusOutput) != ""

	// Check for unpushed commits
	cmd = exec.Command("git", "log", "--oneline", "origin/"+branchName+".."+branchName)
	cmd.Dir = localPath
	output, err := cmd.CombinedOutput()
	if err != nil && !strings.Contains(string(output), "fatal") {
		// Count unpushed commits
		unpushedCount := len(strings.Split(strings.TrimSpace(string(output)), "\n"))
		if unpushedCount > 0 {
			status.HasUnpushed = true
		}
	}

	return status, nil
}

// OpenPullRequest identifies an open pull request.
type OpenPullRequest struct {
	Number int    `json:"number"`
	URL    string `json:"url"`
	Title  string `json:"title"`
}

// FindOpenPullRequest returns the open pull request whose head branch is
// headBranch, or nil if there is none. Requires gh CLI authentication.
func FindOpenPullRequest(owner, repo, headBranch string) (*OpenPullRequest, error) {
	cmd := ghCommand("pr", "list",
		"--repo", fmt.Sprintf("%s/%s", owner, repo),
		"--head", headBranch,
		"--state", "open",
		"--json", "number,url,title",
		"--limit", "1",
	)
	output, err := cmd.Output()
	if err != nil {
		stderr := ""
		if exitErr, ok := err.(*exec.ExitError); ok {
			stderr = string(exitErr.Stderr)
		}
		return nil, fmt.Errorf("failed to list pull requests for %s: %w, output: %s", headBranch, err, stderr)
	}
	return parseOpenPullRequest(output)
}

func parseOpenPullRequest(output []byte) (*OpenPullRequest, error) {
	var prs []OpenPullRequest
	if err := json.Unmarshal(output, &prs); err != nil {
		return nil, fmt.Errorf("failed to parse pull request list: %w", err)
	}
	if len(prs) == 0 {
		return nil, nil
	}
	return &prs[0], nil
}
