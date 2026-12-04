package github

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseOpenPullRequest(t *testing.T) {
	t.Run("none open", func(t *testing.T) {
		pr, err := parseOpenPullRequest([]byte(`[]`))
		if err != nil || pr != nil {
			t.Fatalf("got %+v, %v; want nil, nil", pr, err)
		}
	})

	t.Run("one open", func(t *testing.T) {
		pr, err := parseOpenPullRequest([]byte(`[{"number":82,"url":"https://github.com/o/r/pull/82","title":"T"}]`))
		if err != nil {
			t.Fatal(err)
		}
		if pr == nil || pr.Number != 82 || pr.URL != "https://github.com/o/r/pull/82" || pr.Title != "T" {
			t.Errorf("got %+v", pr)
		}
	})

	t.Run("invalid output is an error, not 'no PR'", func(t *testing.T) {
		if _, err := parseOpenPullRequest([]byte(`not json`)); err == nil {
			t.Error("expected an error for malformed output")
		}
	})
}

func TestParsePRURL(t *testing.T) {
	owner, repo, number, err := parsePRURL("https://github.com/Ataku-B/canonical.com/pull/2")
	if err != nil || owner != "Ataku-B" || repo != "canonical.com" || number != "2" {
		t.Errorf("got %q %q %q, %v", owner, repo, number, err)
	}
	for _, bad := range []string{"", "https://github.com/o/r", "https://github.com/o/r/issues/3", "garbage"} {
		if _, _, _, err := parsePRURL(bad); err == nil {
			t.Errorf("parsePRURL(%q) should fail", bad)
		}
	}
}

func TestPullRequestNumber(t *testing.T) {
	valid := map[string]int{
		"https://github.com/canonical/canonical.com/pull/3153":  3153,
		"https://github.com/canonical/canonical.com/pull/3153/": 3153,
		"  https://github.com/o/r/pull/7\n":                     7,
	}
	for in, want := range valid {
		if got, err := PullRequestNumber(in); err != nil || got != want {
			t.Errorf("PullRequestNumber(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "https://github.com/o/r/pull/", "https://github.com/o/r/pull/abc", "https://github.com/o/r/pull/0"} {
		if _, err := PullRequestNumber(in); err == nil {
			t.Errorf("PullRequestNumber(%q) should fail", in)
		}
	}
}

// fakeGh puts a stand-in "gh" first on PATH. It records its arguments and stdin
// in the returned directory and exits with the given code after printing output.
func fakeGh(t *testing.T, exitCode int, output string) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" > \"" + dir + "/args\"\n" +
		"cat > \"" + dir + "/stdin\"\n" +
		"printf '%s' '" + output + "'\n" +
		"exit " + string(rune('0'+exitCode)) + "\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("APP_GITHUB_TOKEN", "test-token")
	return dir
}

func TestUpdatePRBody_UsesRESTAPIWithBodyOnStdin(t *testing.T) {
	dir := fakeGh(t, 0, "{}")
	body := "## QA\n\n- Open the [DEMO](https://canonical-com-3157.demos.haus/)\n- \"quoted\" `code` \u00e9 \\ backslash\n"

	if err := UpdatePRBody("canonical", "canonical.com", 3157, body); err != nil {
		t.Fatalf("UpdatePRBody: %v", err)
	}

	argsRaw, _ := os.ReadFile(filepath.Join(dir, "args"))
	args := strings.Fields(string(argsRaw))
	want := []string{"api", "--method", "PATCH", "repos/canonical/canonical.com/pulls/3157", "--input", "-"}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Errorf("gh args = %v, want %v", args, want)
	}
	for _, a := range args {
		if a == "edit" || a == "pr" {
			t.Errorf("must not use `gh pr edit` (needs read:org): %v", args)
		}
	}

	stdin, _ := os.ReadFile(filepath.Join(dir, "stdin"))
	var got map[string]string
	if err := json.Unmarshal(stdin, &got); err != nil {
		t.Fatalf("stdin is not JSON: %v\n%s", err, stdin)
	}
	if got["body"] != body || len(got) != 1 {
		t.Errorf("body did not round-trip:\n got: %q\nwant: %q", got["body"], body)
	}
}

func TestUpdatePRBody_Errors(t *testing.T) {
	t.Run("gh failure is reported with its output", func(t *testing.T) {
		fakeGh(t, 1, "HTTP 403: forbidden")
		err := UpdatePRBody("o", "r", 5, "body")
		if err == nil || !strings.Contains(err.Error(), "#5") || !strings.Contains(err.Error(), "forbidden") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("invalid number is rejected before calling gh", func(t *testing.T) {
		if err := UpdatePRBody("o", "r", 0, "body"); err == nil {
			t.Error("expected an error")
		}
	})
}

func TestAddPRAssignees_UsesIssuesAssigneesEndpoint(t *testing.T) {
	dir := fakeGh(t, 0, "{}")

	if err := AddPRAssignees("https://github.com/canonical/canonical.com/pull/3157", []string{"janedoe", "johndoe"}); err != nil {
		t.Fatalf("AddPRAssignees: %v", err)
	}

	argsRaw, _ := os.ReadFile(filepath.Join(dir, "args"))
	got := strings.Fields(string(argsRaw))
	want := []string{"api", "--method", "POST", "repos/canonical/canonical.com/issues/3157/assignees",
		"-f", "assignees[]=janedoe", "-f", "assignees[]=johndoe"}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("gh args = %v, want %v", got, want)
	}
}

func TestAddPRAssignees_Errors(t *testing.T) {
	t.Run("gh failure is reported with the user and its output", func(t *testing.T) {
		fakeGh(t, 1, "HTTP 422: not assignable")
		err := AddPRAssignees("https://github.com/o/r/pull/5", []string{"janedoe"})
		if err == nil || !strings.Contains(err.Error(), "janedoe") || !strings.Contains(err.Error(), "not assignable") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("no assignees does not call gh", func(t *testing.T) {
		dir := fakeGh(t, 1, "must not run")
		if err := AddPRAssignees("https://github.com/o/r/pull/5", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "args")); !os.IsNotExist(err) {
			t.Error("gh must not be called without assignees")
		}
	})
	t.Run("unrecognized URL is rejected before calling gh", func(t *testing.T) {
		dir := fakeGh(t, 0, "{}")
		if err := AddPRAssignees("not-a-pr-url", []string{"janedoe"}); err == nil {
			t.Error("expected an error")
		}
		if _, err := os.Stat(filepath.Join(dir, "args")); !os.IsNotExist(err) {
			t.Error("gh must not be called for an invalid URL")
		}
	})
}
