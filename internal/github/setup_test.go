package github

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// finalizeFixture returns a clone with an uncommitted change on a feature
// branch, whose origin is a local bare repository.
func finalizeFixture(t *testing.T) (clone string) {
	t.Helper()
	root := t.TempDir()
	remote := filepath.Join(root, "remote.git")
	clone = filepath.Join(root, "clone")
	runGit(t, root, "init", "--bare", "-b", "main", remote)
	runGit(t, root, "clone", remote, clone)
	runGit(t, clone, "config", "user.name", "Test")
	runGit(t, clone, "config", "user.email", "test@example.com")
	runGit(t, clone, "checkout", "-b", "bauer/test")
	if err := os.WriteFile(filepath.Join(clone, "page.html"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	return clone
}

// fakeGhByCommand installs a "gh" that prints a PR URL for "pr create" and
// fails any "api" call, which is how the assignment is made.
func fakeGhByCommand(t *testing.T, apiFails bool) {
	t.Helper()
	dir := t.TempDir()
	apiExit := "0"
	if apiFails {
		apiExit = "1"
	}
	script := "#!/bin/sh\n" +
		"case \"$1\" in\n" +
		"pr) echo https://github.com/o/r/pull/9 ;;\n" +
		"api) echo 'HTTP 422: not assignable'; exit " + apiExit + " ;;\n" +
		"esac\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("APP_GITHUB_TOKEN", "test-token")
}

func TestFinalizeGitHubPhase_AssignmentFailureIsAWarning(t *testing.T) {
	fakeGhByCommand(t, true)

	out, err := FinalizeGitHubPhase(GitHubFinalizationInput{
		LocalRepoPath: finalizeFixture(t),
		BranchName:    "bauer/test",
		DefaultBranch: "main",
		Owner:         "o",
		Repo:          "r",
		CommitMessage: "Apply",
		PRTitle:       "Apply",
		Assignees:     []string{"janedoe"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.PullRequest.URL != "https://github.com/o/r/pull/9" {
		t.Errorf("the PR must still be reported, got %+v", out.PullRequest)
	}
	if len(out.Errors) != 0 {
		t.Errorf("a failed assignment must not be an error: %v", out.Errors)
	}
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "not assigned") || !strings.Contains(out.Warnings[0], "janedoe") {
		t.Errorf("warnings = %v", out.Warnings)
	}
}

func TestFinalizeGitHubPhase_AssignsAfterCreation(t *testing.T) {
	fakeGhByCommand(t, false)

	out, err := FinalizeGitHubPhase(GitHubFinalizationInput{
		LocalRepoPath: finalizeFixture(t),
		BranchName:    "bauer/test",
		DefaultBranch: "main",
		Owner:         "o",
		Repo:          "r",
		CommitMessage: "Apply",
		PRTitle:       "Apply",
		Assignees:     []string{"janedoe"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.PullRequest.URL == "" || len(out.Warnings) != 0 || len(out.Errors) != 0 {
		t.Errorf("got %+v, warnings %v, errors %v", out.PullRequest, out.Warnings, out.Errors)
	}
}
