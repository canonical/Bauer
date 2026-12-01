package github

import (
	"bauer/internal/env"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// defaultCommitAuthorName and defaultCommitAuthorEmail are used when no
// git identity is configured, so commits succeed even on hosts (e.g. the
// staging container) that have no global git config for the running user.
const (
	defaultCommitAuthorName  = "Bauer Bot"
	defaultCommitAuthorEmail = "bauer-bot@canonical.com"
)

// gitIdentityArgs returns "-c" flags that pin the git commit author/committer
// identity, overridable via GIT_USER_NAME / GIT_USER_EMAIL.
func gitIdentityArgs() []string {
	name := env.GetGoEnv("GIT_USER_NAME")
	if name == "" {
		name = defaultCommitAuthorName
	}
	email := env.GetGoEnv("GIT_USER_EMAIL")
	if email == "" {
		email = defaultCommitAuthorEmail
	}
	return []string{"-c", "user.name=" + name, "-c", "user.email=" + email}
}

type Repository struct {
	Owner     string
	Name      string
	LocalPath string
	HTTPURL   string
}

// ParseGitHubRepo parses a GitHub repo string in various formats
// Supports: "owner/repo", "https://github.com/owner/repo", "git@github.com:owner/repo.git"
func ParseGitHubRepo(input string) (*Repository, error) {
	var owner, name string

	// Handle HTTPS URL
	if strings.HasPrefix(input, "https://github.com/") {
		parts := strings.TrimPrefix(input, "https://github.com/")
		parts = strings.TrimSuffix(parts, ".git")
		segments := strings.Split(parts, "/")
		if len(segments) < 2 {
			return nil, fmt.Errorf("invalid GitHub URL: %s", input)
		}
		owner, name = segments[0], segments[1]
	} else if strings.HasPrefix(input, "git@github.com:") {
		// Handle SSH URL
		parts := strings.TrimPrefix(input, "git@github.com:")
		parts = strings.TrimSuffix(parts, ".git")
		segments := strings.Split(parts, "/")
		if len(segments) < 2 {
			return nil, fmt.Errorf("invalid GitHub SSH URL: %s", input)
		}
		owner, name = segments[0], segments[1]
	} else if strings.Contains(input, "/") && !strings.Contains(input, "://") {
		// Handle "owner/repo" format
		segments := strings.Split(input, "/")
		if len(segments) != 2 {
			return nil, fmt.Errorf("invalid repo format: %s, expected 'owner/repo'", input)
		}
		owner, name = segments[0], segments[1]
	} else {
		return nil, fmt.Errorf("invalid GitHub repo format: %s", input)
	}

	return &Repository{
		Owner:   owner,
		Name:    name,
		HTTPURL: fmt.Sprintf("https://github.com/%s/%s.git", owner, name),
	}, nil
}

// gitCommand builds an exec.Cmd for a git subcommand that talks to a remote.
// When a GitHub token is available it is forwarded via GH_TOKEN/GITHUB_TOKEN
// so gh's credential helper (wired by SetupGitHubAuth) can authenticate this
// one subprocess directly, without needing a persisted/validated gh login.
func gitCommand(dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if token, err := GetGitHubToken(); err == nil && token != "" {
		cmd.Env = append(os.Environ(), "GH_TOKEN="+token, "GITHUB_TOKEN="+token)
	}
	return cmd
}

// cloneRepo ensures the parent directory of localPath exists and clones repo
// into localPath. On success it records the clone location on repo.
func cloneRepo(repo *Repository, localPath string) error {
	if err := os.MkdirAll(filepath.Dir(localPath), 0755); err != nil {
		return fmt.Errorf("failed to create parent directory: %w", err)
	}
	cmd := gitCommand("", "clone", repo.HTTPURL, localPath)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to clone repo: %w, output: %s", err, output)
	}
	repo.LocalPath = localPath
	return nil
}

// CloneOrUpdateRepo clones or updates a repository at the specified local path
func CloneOrUpdateRepo(repo *Repository, localPath string) error {
	info, err := os.Stat(localPath)

	// If path doesn't exist, clone
	if os.IsNotExist(err) {
		return cloneRepo(repo, localPath)
	}

	if err != nil {
		return fmt.Errorf("error checking path: %w", err)
	}

	// If path exists but is not a directory, error
	if !info.IsDir() {
		return fmt.Errorf("path exists but is not a directory: %s", localPath)
	}

	// If directory exists and is a git repo, pull latest
	if isGitRepo(localPath) {
		// Ensure origin points to the expected URL before fetching.
		remoteCmd := exec.Command("git", "remote", "get-url", "origin")
		remoteCmd.Dir = localPath
		remoteOut, remoteErr := remoteCmd.CombinedOutput()
		if remoteErr != nil {
			// origin does not exist — add it.
			addCmd := exec.Command("git", "remote", "add", "origin", repo.HTTPURL)
			addCmd.Dir = localPath
			if out, err := addCmd.CombinedOutput(); err != nil {
				return fmt.Errorf("failed to add origin remote: %w, output: %s", err, out)
			}
		} else if strings.TrimSpace(string(remoteOut)) != repo.HTTPURL {
			// origin exists but points elsewhere — update it.
			setCmd := exec.Command("git", "remote", "set-url", "origin", repo.HTTPURL)
			setCmd.Dir = localPath
			if out, err := setCmd.CombinedOutput(); err != nil {
				return fmt.Errorf("failed to update origin remote: %w, output: %s", err, out)
			}
		}

		cmd := gitCommand(localPath, "fetch", "origin")
		if output, err := cmd.CombinedOutput(); err != nil {
			// The local repo may be corrupted (e.g. "pack has unresolved deltas").
			// Remove it and fall back to a fresh clone.
			if removeErr := os.RemoveAll(localPath); removeErr != nil {
				return fmt.Errorf("failed to fetch from remote: %w, output: %s (also failed to remove corrupted repo: %v)", err, output, removeErr)
			}
			if cloneErr := cloneRepo(repo, localPath); cloneErr != nil {
				return fmt.Errorf("failed to fetch from remote: %w, output: %s (re-clone also failed: %v)", err, output, cloneErr)
			}
			return nil
		}

		cmd = gitCommand(localPath, "pull", "origin", getDefaultBranch(localPath))
		if _, err := cmd.CombinedOutput(); err != nil {
			// Non-fatal: might be on a different branch
			fmt.Printf("Warning: failed to pull latest: %v\n", err)
		}
		repo.LocalPath = localPath
		return nil
	}

	// Directory exists but is not a valid git repository (e.g. a leftover or
	// partially-cloned directory with a broken .git). Remove it and clone fresh.
	if err := os.RemoveAll(localPath); err != nil {
		return fmt.Errorf("path exists but is not a git repository and could not be removed: %s: %w", localPath, err)
	}
	if err := cloneRepo(repo, localPath); err != nil {
		return fmt.Errorf("clone after removing broken directory: %w", err)
	}
	return nil
}

func RemoveLocalRepo(localPath string) error {
	info, err := os.Stat(localPath)

	// If path doesn't exist, nothing to remove
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("error checking path: %w", err)
	}

	// If path exists but is not a directory, error
	if !info.IsDir() {
		return fmt.Errorf("path exists but is not a directory: %s", localPath)
	}

	// Remove the directory
	if err := os.RemoveAll(localPath); err != nil {
		return fmt.Errorf("failed to remove directory: %w", err)
	}

	return nil
}

// GetDefaultBranch returns the default branch name (main or master)
func GetDefaultBranch(localPath string) (string, error) {
	name := getDefaultBranch(localPath)
	return name, nil
}

// CreateFeatureBranch creates a new feature branch and checks it out
func CreateFeatureBranch(localPath, branchName string) error {
	// Checkout to default branch
	defaultBranch := getDefaultBranch(localPath)
	cmd := exec.Command("git", "checkout", defaultBranch)
	cmd.Dir = localPath
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to checkout to %s: %w, output: %s", defaultBranch, err, output)
	}

	// Pull latest changes
	cmd = gitCommand(localPath, "pull", "--ff-only", "origin", defaultBranch)
	if output, err := cmd.CombinedOutput(); err != nil {
		// In automation, local default can diverge from origin due to previous runs.
		// Force sync local default branch to remote default and continue.
		resetCmd := exec.Command("git", "reset", "--hard", fmt.Sprintf("origin/%s", defaultBranch))
		resetCmd.Dir = localPath
		if resetOut, resetErr := resetCmd.CombinedOutput(); resetErr != nil {
			return fmt.Errorf("failed to pull latest from %s: %w, output: %s (and failed to hard reset to origin/%s: %v, output: %s)", defaultBranch, err, output, defaultBranch, resetErr, resetOut)
		}
	}

	// Create new branch
	cmd = exec.Command("git", "checkout", "-b", branchName)
	cmd.Dir = localPath
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to create branch %s: %w, output: %s", branchName, err, output)
	}

	return nil
}

// GetCurrentBranch returns the current branch name
func GetCurrentBranch(localPath string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = localPath
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to get current branch: %w", err)
	}
	return strings.TrimSpace(string(output)), nil
}

// GetStatus returns git status in machine-readable format
func GetStatus(localPath string) (string, error) {
	cmd := exec.Command("git", "status", "--porcelain")
	cmd.Dir = localPath
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to get git status: %w", err)
	}
	return string(output), nil
}

// CommitChanges stages all changes and commits with a message
func CommitChanges(localPath, message string) error {
	// Stage all changes
	cmd := exec.Command("git", "add", ".")
	cmd.Dir = localPath
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to stage changes: %w, output: %s", err, output)
	}

	// Exclude specific files from commit
	excludeFiles := []string{
		"bauer-doc-suggestions.json",
		"bauer-output/",
	}
	for _, file := range excludeFiles {
		cmd := exec.Command("git", "reset", "HEAD", file)
		cmd.Dir = localPath
		// Ignore error if file doesn't exist
		cmd.CombinedOutput()
	}

	// Check if there are changes to commit
	status, err := GetStatus(localPath)
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) == "" {
		return fmt.Errorf("no changes to commit")
	}

	// Commit
	commitArgs := append(gitIdentityArgs(), "commit", "-m", message)
	cmd = exec.Command("git", commitArgs...)
	cmd.Dir = localPath
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to commit changes: %w, output: %s", err, output)
	}

	return nil
}

// CommitFiles stages only the provided files and commits them with a message.
func CommitFiles(localPath, message string, files []string) error {
	if len(files) == 0 {
		return fmt.Errorf("no files provided to commit")
	}

	args := []string{"add", "--"}
	args = append(args, files...)
	cmd := exec.Command("git", args...)
	cmd.Dir = localPath
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to stage files: %w, output: %s", err, output)
	}

	cmd = exec.Command("git", "diff", "--cached", "--name-only")
	cmd.Dir = localPath
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to inspect staged files: %w, output: %s", err, output)
	}
	if strings.TrimSpace(string(output)) == "" {
		return fmt.Errorf("no staged changes to commit")
	}

	commitArgs := append(gitIdentityArgs(), "commit", "-m", message)
	cmd = exec.Command("git", commitArgs...)
	cmd.Dir = localPath
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to commit files: %w, output: %s", err, output)
	}

	return nil
}

// GetHeadCommitSHA returns the SHA of HEAD in the given repository.
func GetHeadCommitSHA(localPath string) (string, error) {
	cmd := exec.Command("git", "rev-parse", "HEAD")
	cmd.Dir = localPath
	output, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("failed to read HEAD commit SHA: %w, output: %s", err, output)
	}
	return strings.TrimSpace(string(output)), nil
}

// PushBranch pushes the specified branch to remote.
//
// Branch names are deterministic per job, so a retry can find a leftover branch
// from an earlier run that failed after pushing (or whose PR was closed).
// --force-with-lease replaces it, but refuses if someone pushed to the branch
// since we last fetched it.
func PushBranch(localPath, branchName string) error {
	cmd := gitCommand(localPath, "push", "--force-with-lease", "origin", branchName)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to push branch %s: %w, output: %s", branchName, err, output)
	}
	return nil
}

// DeleteLocalBranch deletes a local branch (without force)
func DeleteLocalBranch(localPath, branchName string) error {
	cmd := exec.Command("git", "branch", "-d", branchName)
	cmd.Dir = localPath
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to delete local branch %s: %w, output: %s", branchName, err, output)
	}
	return nil
}

// Helper functions

func isGitRepo(path string) bool {
	// A .git directory must exist...
	gitDir := filepath.Join(path, ".git")
	info, err := os.Stat(gitDir)
	if err != nil || !info.IsDir() {
		return false
	}
	// ...and git must recognize it as a valid working tree. This guards against
	// leftover or partially-cloned directories that contain a .git folder but
	// are missing essential metadata (HEAD, config, index).
	cmd := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	cmd.Dir = path
	return cmd.Run() == nil
}

func getDefaultBranch(localPath string) string {
	// Get branch from origin/HEAD
	cmd := exec.Command("git", "symbolic-ref", "refs/remotes/origin/HEAD")
	cmd.Dir = localPath
	output, err := cmd.CombinedOutput()
	if err == nil {
		ref := strings.TrimSpace(string(output))
		// Format: "refs/remotes/origin/main" or "refs/remotes/origin/master"
		parts := strings.Split(ref, "/")
		if len(parts) > 0 {
			return parts[len(parts)-1]
		}
	}

	cmd = exec.Command("git", "rev-parse", "--verify", "origin/main")
	cmd.Dir = localPath
	if err := cmd.Run(); err == nil {
		return "main"
	}

	return "master"
}
