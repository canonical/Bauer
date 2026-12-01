package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"bauer/internal/openrouter"
)

const (
	maxReadBytes       = 64 << 10
	maxSearchFileBytes = 1 << 20
	maxSearchResults   = 50
	maxFindResults     = 100
	maxListEntries     = 500
	maxMatchLineLen    = 300
)

// skippedDirs are never descended into by find_files and search_files.
var skippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	".venv":        true,
	"__pycache__":  true,
}

// toolbox exposes a fixed set of file tools confined to a single repository
// directory. The model has no shell access.
type toolbox struct {
	root     string // absolute, symlink-resolved repository root
	handlers map[string]func(args json.RawMessage) (string, error)
}

func newToolbox(repoDir string) (*toolbox, error) {
	abs, err := filepath.Abs(repoDir)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve repository directory: %w", err)
	}
	info, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", repoDir)
	}

	t := &toolbox{root: root}
	t.handlers = map[string]func(json.RawMessage) (string, error){
		"list_directory":  t.listDirectory,
		"find_files":      t.findFiles,
		"search_files":    t.searchFiles,
		"read_file":       t.readFile,
		"replace_in_file": t.replaceInFile,
		"create_file":     t.createFile,
	}
	return t, nil
}

// execute runs a tool call and always returns text for the model; failures are
// reported as "error: ..." so the model can correct itself.
func (t *toolbox) execute(name, arguments string) string {
	handler, ok := t.handlers[name]
	if !ok {
		return fmt.Sprintf("error: unknown tool %q", name)
	}
	if strings.TrimSpace(arguments) == "" {
		arguments = "{}"
	}
	out, err := handler(json.RawMessage(arguments))
	if err != nil {
		return "error: " + err.Error()
	}
	if out == "" {
		return "ok"
	}
	return out
}

// resolve maps a model-supplied relative path to an absolute path inside the
// repository. Writes are additionally refused under .github.
func (t *toolbox) resolve(rel string, write bool) (string, error) {
	rel = strings.TrimSpace(rel)
	if rel == "" {
		rel = "."
	}
	if filepath.IsAbs(rel) {
		return "", errors.New("paths must be relative to the repository root")
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", errors.New("path escapes the repository")
	}

	first := strings.Split(clean, string(filepath.Separator))[0]
	if strings.EqualFold(first, ".git") {
		return "", errors.New("access to .git is not allowed")
	}
	if write && strings.EqualFold(first, ".github") {
		return "", errors.New("modifying .github is not allowed")
	}

	abs := filepath.Join(t.root, clean)
	if err := t.ensureInsideRoot(abs); err != nil {
		return "", err
	}
	return abs, nil
}

// ensureInsideRoot rejects paths that reach outside the repository through
// symlinks. For paths that do not exist yet, the nearest existing ancestor is
// checked instead.
func (t *toolbox) ensureInsideRoot(abs string) error {
	existing := abs
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			return errors.New("path escapes the repository")
		}
		existing = parent
	}
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return fmt.Errorf("resolve path: %w", err)
	}
	rel, err := filepath.Rel(t.root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return errors.New("path escapes the repository")
	}
	return nil
}

func (t *toolbox) relative(abs string) string {
	rel, err := filepath.Rel(t.root, abs)
	if err != nil {
		return abs
	}
	return filepath.ToSlash(rel)
}

func (t *toolbox) listDirectory(raw json.RawMessage) (string, error) {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	abs, err := t.resolve(args.Path, false)
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return "", err
	}

	var lines []string
	for _, e := range entries {
		if skippedDirs[e.Name()] {
			continue
		}
		name := e.Name()
		if e.IsDir() {
			name += "/"
		}
		lines = append(lines, name)
	}
	if len(lines) > maxListEntries {
		extra := len(lines) - maxListEntries
		lines = append(lines[:maxListEntries], fmt.Sprintf("... %d more entries not shown", extra))
	}
	if len(lines) == 0 {
		return "(empty directory)", nil
	}
	return strings.Join(lines, "\n"), nil
}

func (t *toolbox) findFiles(raw json.RawMessage) (string, error) {
	var args struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	query := strings.ToLower(strings.TrimSpace(args.Query))
	if query == "" {
		return "", errors.New("query is required")
	}

	var matches []string
	truncated := false
	err := filepath.WalkDir(t.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skippedDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		rel := t.relative(path)
		if strings.Contains(strings.ToLower(rel), query) {
			if len(matches) >= maxFindResults {
				truncated = true
				return filepath.SkipAll
			}
			matches = append(matches, rel)
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "no files found", nil
	}
	sort.Strings(matches)
	out := strings.Join(matches, "\n")
	if truncated {
		out += fmt.Sprintf("\n... results limited to %d; use a more specific query", maxFindResults)
	}
	return out, nil
}

func (t *toolbox) searchFiles(raw json.RawMessage) (string, error) {
	var args struct {
		Query string `json:"query"`
		Path  string `json:"path"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	query := strings.ToLower(args.Query)
	if strings.TrimSpace(query) == "" {
		return "", errors.New("query is required")
	}
	start, err := t.resolve(args.Path, false)
	if err != nil {
		return "", err
	}

	var results []string
	truncated := false
	err = filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if skippedDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.Size() > maxSearchFileBytes {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil || isBinary(data) {
			return nil
		}
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(strings.ToLower(line), query) {
				continue
			}
			if len(results) >= maxSearchResults {
				truncated = true
				return filepath.SkipAll
			}
			results = append(results, fmt.Sprintf("%s:%d: %s", t.relative(path), i+1, clip(strings.TrimSpace(line), maxMatchLineLen)))
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(results) == 0 {
		return "no matches found", nil
	}
	out := strings.Join(results, "\n")
	if truncated {
		out += fmt.Sprintf("\n... results limited to %d; narrow the query or path", maxSearchResults)
	}
	return out, nil
}

func (t *toolbox) readFile(raw json.RawMessage) (string, error) {
	var args struct {
		Path      string `json:"path"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	abs, err := t.resolve(args.Path, false)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("path is a directory; use list_directory")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	if isBinary(data) {
		return "", errors.New("file is binary")
	}

	lines := strings.Split(string(data), "\n")
	total := len(lines)
	start, end := 1, total
	if args.StartLine > 0 {
		start = args.StartLine
	}
	if args.EndLine > 0 && args.EndLine < total {
		end = args.EndLine
	}
	if start > total {
		return "", fmt.Errorf("start_line %d is past the end of the file (%d lines)", start, total)
	}
	if end < start {
		return "", errors.New("end_line must not be before start_line")
	}

	text := strings.Join(lines[start-1:end], "\n")
	note := ""
	if len(text) > maxReadBytes {
		text = text[:maxReadBytes]
		// Report the last line that was returned in full.
		shown := start + strings.Count(text, "\n") - 1
		note = fmt.Sprintf("\n[output truncated at %d bytes; continue with start_line=%d]", maxReadBytes, shown+1)
	}
	if start != 1 || end != total || note != "" {
		return fmt.Sprintf("[%s lines %d-%d of %d]\n%s%s", args.Path, start, end, total, text, note), nil
	}
	return text, nil
}

func (t *toolbox) replaceInFile(raw json.RawMessage) (string, error) {
	var args struct {
		Path    string `json:"path"`
		OldText string `json:"old_text"`
		NewText string `json:"new_text"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if args.OldText == "" {
		return "", errors.New("old_text is required and must not be empty")
	}
	if args.OldText == args.NewText {
		return "", errors.New("old_text and new_text are identical")
	}
	abs, err := t.resolve(args.Path, true)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if info.IsDir() {
		return "", errors.New("path is a directory")
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}

	content := string(data)
	switch n := strings.Count(content, args.OldText); {
	case n == 0:
		return "", errors.New("old_text was not found; re-read the file and copy the text exactly, including whitespace and markup")
	case n > 1:
		return "", fmt.Errorf("old_text matches %d places; include more surrounding text so it is unique", n)
	}

	updated := strings.Replace(content, args.OldText, args.NewText, 1)
	if err := os.WriteFile(abs, []byte(updated), info.Mode().Perm()); err != nil {
		return "", err
	}
	return fmt.Sprintf("replaced 1 occurrence in %s", args.Path), nil
}

func (t *toolbox) createFile(raw json.RawMessage) (string, error) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if strings.TrimSpace(args.Path) == "" {
		return "", errors.New("path is required")
	}
	abs, err := t.resolve(args.Path, true)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(abs); err == nil {
		return "", errors.New("file already exists; use replace_in_file to edit it")
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(abs, []byte(args.Content), 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("created %s", args.Path), nil
}

func isBinary(data []byte) bool {
	n := len(data)
	if n > 8000 {
		n = 8000
	}
	for _, b := range data[:n] {
		if b == 0 {
			return true
		}
	}
	return false
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// definitions returns the tool schemas advertised to the model.
func definitions() []openrouter.Tool {
	obj := func(required []string, props map[string]any) map[string]any {
		return map[string]any{"type": "object", "properties": props, "required": required}
	}
	str := func(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }
	integer := func(desc string) map[string]any { return map[string]any{"type": "integer", "description": desc} }
	tool := func(name, desc string, params map[string]any) openrouter.Tool {
		return openrouter.Tool{Type: "function", Function: openrouter.ToolFunction{Name: name, Description: desc, Parameters: params}}
	}

	return []openrouter.Tool{
		tool("list_directory", "List the entries of a directory. Directories end with '/'.",
			obj(nil, map[string]any{"path": str("Directory relative to the repository root. Defaults to the root.")})),
		tool("find_files", "Find files whose path contains the query (case-insensitive substring).",
			obj([]string{"query"}, map[string]any{"query": str("Substring of the path, e.g. 'desktop/index.html'.")})),
		tool("search_files", "Search file contents for a literal, case-insensitive string. Returns path:line: text.",
			obj([]string{"query"}, map[string]any{
				"query": str("Literal text to search for. Prefer short, distinctive fragments."),
				"path":  str("Optional directory to restrict the search to."),
			})),
		tool("read_file", "Read a text file, optionally a line range. Large files are truncated; use start_line/end_line to page.",
			obj([]string{"path"}, map[string]any{
				"path":       str("File path relative to the repository root."),
				"start_line": integer("First line to return (1-based)."),
				"end_line":   integer("Last line to return (inclusive)."),
			})),
		tool("replace_in_file", "Replace exactly one occurrence of old_text with new_text. Fails if old_text is missing or ambiguous. Use an empty new_text to delete text.",
			obj([]string{"path", "old_text", "new_text"}, map[string]any{
				"path":     str("File path relative to the repository root."),
				"old_text": str("Exact existing text, including whitespace and markup. Must be unique in the file."),
				"new_text": str("Replacement text."),
			})),
		tool("create_file", "Create a new file. Fails if the file already exists. Parent directories are created.",
			obj([]string{"path", "content"}, map[string]any{
				"path":    str("New file path relative to the repository root."),
				"content": str("Full file content."),
			})),
	}
}
