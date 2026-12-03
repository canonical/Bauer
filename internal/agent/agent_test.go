package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bauer/internal/openrouter"
)

// newRepo creates a temp repository with the given files and returns its path.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func newTools(t *testing.T, files map[string]string) (*toolbox, string) {
	t.Helper()
	dir := newRepo(t, files)
	tb, err := newToolbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	return tb, dir
}

func args(t *testing.T, v map[string]any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestToolbox_PathSandbox(t *testing.T) {
	tb, dir := newTools(t, map[string]string{
		"templates/index.html": "hello",
		".git/config":          "secret",
		".github/ci.yaml":      "ci",
	})
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "linkdir")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		tool string
		args map[string]any
	}{
		{"parent traversal", "read_file", map[string]any{"path": "../outside.txt"}},
		{"nested traversal", "read_file", map[string]any{"path": "templates/../../outside.txt"}},
		{"absolute path", "read_file", map[string]any{"path": outside}},
		{"git directory", "read_file", map[string]any{"path": ".git/config"}},
		{"git directory case", "list_directory", map[string]any{"path": ".GIT"}},
		{"symlinked file", "read_file", map[string]any{"path": "link.txt"}},
		{"symlinked dir", "list_directory", map[string]any{"path": "linkdir"}},
		{"write through symlink", "create_file", map[string]any{"path": "linkdir/new.txt", "content": "x"}},
		{"write to github dir", "replace_in_file", map[string]any{"path": ".github/ci.yaml", "old_text": "ci", "new_text": "pwn"}},
		{"create in github dir", "create_file", map[string]any{"path": ".github/workflows/x.yaml", "content": "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tb.execute(tt.tool, args(t, tt.args))
			if !strings.HasPrefix(got, "error:") {
				t.Fatalf("expected an error, got %q", got)
			}
		})
	}

	if data, _ := os.ReadFile(filepath.Join(dir, ".github", "ci.yaml")); string(data) != "ci" {
		t.Errorf(".github/ci.yaml was modified: %q", data)
	}
	if data, _ := os.ReadFile(outside); string(data) != "outside" {
		t.Errorf("file outside the repo was modified: %q", data)
	}
}

func TestToolbox_ReplaceInFile(t *testing.T) {
	tb, dir := newTools(t, map[string]string{
		"a.html": "<h1>Old title</h1>\n<p>Keep</p>\n<p>Keep</p>\n",
	})
	read := func() string {
		data, _ := os.ReadFile(filepath.Join(dir, "a.html"))
		return string(data)
	}

	t.Run("unique match is replaced", func(t *testing.T) {
		got := tb.execute("replace_in_file", args(t, map[string]any{"path": "a.html", "old_text": "Old title", "new_text": "New title"}))
		if strings.HasPrefix(got, "error:") {
			t.Fatal(got)
		}
		if !strings.Contains(read(), "<h1>New title</h1>") {
			t.Errorf("file = %q", read())
		}
	})

	t.Run("ambiguous match is rejected", func(t *testing.T) {
		before := read()
		got := tb.execute("replace_in_file", args(t, map[string]any{"path": "a.html", "old_text": "<p>Keep</p>", "new_text": "<p>X</p>"}))
		if !strings.Contains(got, "matches 2 places") {
			t.Errorf("got %q", got)
		}
		if read() != before {
			t.Error("file changed despite ambiguous match")
		}
	})

	t.Run("missing text is rejected", func(t *testing.T) {
		got := tb.execute("replace_in_file", args(t, map[string]any{"path": "a.html", "old_text": "nope", "new_text": "x"}))
		if !strings.Contains(got, "not found") {
			t.Errorf("got %q", got)
		}
	})

	t.Run("empty new_text deletes", func(t *testing.T) {
		got := tb.execute("replace_in_file", args(t, map[string]any{"path": "a.html", "old_text": "<h1>New title</h1>\n", "new_text": ""}))
		if strings.HasPrefix(got, "error:") {
			t.Fatal(got)
		}
		if strings.Contains(read(), "h1") {
			t.Errorf("file = %q", read())
		}
	})

	t.Run("empty old_text is rejected", func(t *testing.T) {
		got := tb.execute("replace_in_file", args(t, map[string]any{"path": "a.html", "old_text": "", "new_text": "x"}))
		if !strings.HasPrefix(got, "error:") {
			t.Errorf("got %q", got)
		}
	})
}

func TestToolbox_CreateFile(t *testing.T) {
	tb, dir := newTools(t, map[string]string{"existing.html": "keep"})

	got := tb.execute("create_file", args(t, map[string]any{"path": "templates/new/page.html", "content": "<p>hi</p>"}))
	if strings.HasPrefix(got, "error:") {
		t.Fatal(got)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "templates", "new", "page.html")); string(data) != "<p>hi</p>" {
		t.Errorf("content = %q", data)
	}

	got = tb.execute("create_file", args(t, map[string]any{"path": "existing.html", "content": "overwrite"}))
	if !strings.Contains(got, "already exists") {
		t.Errorf("got %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "existing.html")); string(data) != "keep" {
		t.Errorf("existing file was overwritten: %q", data)
	}
}

func TestToolbox_ReadAndExplore(t *testing.T) {
	tb, _ := newTools(t, map[string]string{
		"templates/desktop/index.html": "line1\nUbuntu Desktop\nline3\nline4",
		"templates/server/index.html":  "no match here",
		"node_modules/x/index.js":      "Ubuntu Desktop",
		".git/HEAD":                    "Ubuntu Desktop",
		"bin/blob":                     "Ubuntu\x00Desktop",
	})

	if got := tb.execute("read_file", args(t, map[string]any{"path": "templates/desktop/index.html"})); got != "line1\nUbuntu Desktop\nline3\nline4" {
		t.Errorf("read_file = %q", got)
	}
	got := tb.execute("read_file", args(t, map[string]any{"path": "templates/desktop/index.html", "start_line": 2, "end_line": 3}))
	if !strings.Contains(got, "lines 2-3 of 4") || !strings.Contains(got, "Ubuntu Desktop\nline3") || strings.Contains(got, "line4") {
		t.Errorf("ranged read_file = %q", got)
	}
	if got := tb.execute("read_file", args(t, map[string]any{"path": "bin/blob"})); !strings.Contains(got, "binary") {
		t.Errorf("binary read = %q", got)
	}

	if got := tb.execute("search_files", args(t, map[string]any{"query": "ubuntu desktop"})); got != "templates/desktop/index.html:2: Ubuntu Desktop" {
		t.Errorf("search_files = %q (must skip .git, node_modules and binaries)", got)
	}
	if got := tb.execute("search_files", args(t, map[string]any{"query": "absent"})); got != "no matches found" {
		t.Errorf("search_files miss = %q", got)
	}

	if got := tb.execute("find_files", args(t, map[string]any{"query": "DESKTOP/index"})); got != "templates/desktop/index.html" {
		t.Errorf("find_files = %q", got)
	}

	got = tb.execute("list_directory", args(t, map[string]any{}))
	if got != "bin/\ntemplates/" {
		t.Errorf("list_directory = %q, want .git and node_modules hidden", got)
	}
}

func TestToolbox_ReadFileTruncates(t *testing.T) {
	tb, _ := newTools(t, map[string]string{"big.txt": strings.Repeat("0123456789\n", maxReadBytes/5)})

	got := tb.execute("read_file", args(t, map[string]any{"path": "big.txt"}))
	if !strings.Contains(got, "output truncated") || !strings.Contains(got, "continue with start_line=") {
		t.Errorf("expected truncation notice, got tail %q", got[len(got)-120:])
	}
}

func TestToolbox_UnknownToolAndBadArguments(t *testing.T) {
	tb, _ := newTools(t, nil)
	if got := tb.execute("rm_rf", "{}"); !strings.HasPrefix(got, "error:") {
		t.Errorf("unknown tool = %q", got)
	}
	if got := tb.execute("read_file", "{not json"); !strings.HasPrefix(got, "error:") {
		t.Errorf("bad json = %q", got)
	}
}

// fakeClient replays canned responses and records the requests it receives.
type fakeClient struct {
	responses []*openrouter.ChatResponse
	err       error
	requests  []openrouter.ChatRequest
}

func (f *fakeClient) Chat(_ context.Context, req openrouter.ChatRequest) (*openrouter.ChatResponse, error) {
	f.requests = append(f.requests, req)
	if f.err != nil {
		return nil, f.err
	}
	if len(f.requests) > len(f.responses) {
		return nil, errors.New("fakeClient: no more responses")
	}
	return f.responses[len(f.requests)-1], nil
}

func toolCallResponse(id, name string, arguments map[string]any) *openrouter.ChatResponse {
	b, _ := json.Marshal(arguments)
	return &openrouter.ChatResponse{
		Choices: []openrouter.Choice{{Message: openrouter.Message{
			Role: "assistant",
			ToolCalls: []openrouter.ToolCall{{
				ID: id, Type: "function",
				Function: openrouter.FunctionCall{Name: name, Arguments: string(b)},
			}},
		}}},
		Usage: openrouter.Usage{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, Cost: 0.01},
	}
}

func textResponse(content string) *openrouter.ChatResponse {
	return &openrouter.ChatResponse{
		Choices: []openrouter.Choice{{Message: openrouter.Message{Role: "assistant", Content: content}}},
		Usage:   openrouter.Usage{PromptTokens: 100, CompletionTokens: 10, TotalTokens: 110, Cost: 0.01},
	}
}

func TestRun_EditsFilesThroughToolCalls(t *testing.T) {
	dir := newRepo(t, map[string]string{"templates/index.html": "<h1>Old</h1>"})
	client := &fakeClient{responses: []*openrouter.ChatResponse{
		toolCallResponse("c1", "find_files", map[string]any{"query": "index.html"}),
		toolCallResponse("c2", "replace_in_file", map[string]any{"path": "templates/index.html", "old_text": "Old", "new_text": "New"}),
		textResponse("Updated templates/index.html."),
	}}

	res, err := Run(context.Background(), Config{Client: client, RepoDir: dir}, "change Old to New")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	if data, _ := os.ReadFile(filepath.Join(dir, "templates", "index.html")); string(data) != "<h1>New</h1>" {
		t.Errorf("file = %q", data)
	}
	if res.Summary != "Updated templates/index.html." || res.Turns != 3 || res.ToolCalls != 2 {
		t.Errorf("result = %+v", res)
	}
	if res.Usage.TotalTokens != 330 || res.Usage.Cost < 0.0299 || res.Usage.Cost > 0.0301 {
		t.Errorf("usage not accumulated: %+v", res.Usage)
	}

	// The conversation must carry tool results back, keyed by tool call id.
	last := client.requests[2].Messages
	if tool := last[len(last)-1]; tool.Role != "tool" || tool.ToolCallID != "c2" || !strings.Contains(tool.Content, "replaced 1 occurrence") {
		t.Errorf("last tool message = %+v", tool)
	}
	first := client.requests[0]
	if first.Messages[0].Role != "system" || first.Messages[1].Content != "change Old to New" || !first.Messages[1].CacheBreakpoint {
		t.Errorf("unexpected initial messages: %+v", first.Messages)
	}
}

func TestDefinitionsMatchHandlers(t *testing.T) {
	tb, _ := newTools(t, nil)
	defs := definitions()
	if len(defs) != len(tb.handlers) {
		t.Fatalf("%d tools advertised, %d handlers registered", len(defs), len(tb.handlers))
	}
	for _, d := range defs {
		if _, ok := tb.handlers[d.Function.Name]; !ok {
			t.Errorf("tool %q is advertised but has no handler", d.Function.Name)
		}
	}
}

func TestRun_ToolErrorsAreReportedToTheModel(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "x"})
	client := &fakeClient{responses: []*openrouter.ChatResponse{
		toolCallResponse("c1", "read_file", map[string]any{"path": "../etc/passwd"}),
		textResponse("could not read"),
	}}

	res, err := Run(context.Background(), Config{Client: client, RepoDir: dir}, "task")
	if err != nil {
		t.Fatalf("Run must survive tool errors: %v", err)
	}
	if res.Summary != "could not read" {
		t.Errorf("summary = %q", res.Summary)
	}
	msgs := client.requests[1].Messages
	if got := msgs[len(msgs)-1].Content; !strings.HasPrefix(got, "error:") {
		t.Errorf("tool message = %q, want an error", got)
	}
}

func TestRun_FailsAfterMaxTurns(t *testing.T) {
	dir := newRepo(t, map[string]string{"a.txt": "x"})
	loop := toolCallResponse("c", "list_directory", map[string]any{})
	client := &fakeClient{responses: []*openrouter.ChatResponse{loop, loop, loop, loop}}

	res, err := Run(context.Background(), Config{Client: client, RepoDir: dir, MaxTurns: 3}, "task")
	if err == nil || !strings.Contains(err.Error(), "did not finish within 3 turns") {
		t.Fatalf("err = %v", err)
	}
	if res == nil || res.Turns != 3 {
		t.Errorf("result = %+v", res)
	}
}

func TestRun_PropagatesModelErrors(t *testing.T) {
	dir := newRepo(t, nil)
	client := &fakeClient{err: errors.New("boom")}

	if _, err := Run(context.Background(), Config{Client: client, RepoDir: dir}, "task"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v", err)
	}
}

func TestRun_ValidatesConfig(t *testing.T) {
	dir := newRepo(t, nil)
	if _, err := Run(context.Background(), Config{RepoDir: dir}, "task"); err == nil {
		t.Error("expected error without client")
	}
	if _, err := Run(context.Background(), Config{Client: &fakeClient{}, RepoDir: dir}, ""); err == nil {
		t.Error("expected error without task")
	}
	if _, err := Run(context.Background(), Config{Client: &fakeClient{}, RepoDir: filepath.Join(dir, "missing")}, "task"); err == nil {
		t.Error("expected error for missing repo directory")
	}
}
