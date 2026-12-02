// Package code is the extension that helps an agent write code:
// language servers answer where things are defined and used, and every
// change to a file comes back with the problems now in it.
package code

import (
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/scanner"
	"go/token"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/internal/userconfig"
	"github.com/latebit-io/nib/kit/lsp"
	"github.com/latebit-io/nib/kit/permission"
	"github.com/latebit-io/nib/kit/tools/files"
)

// Name is what configuration and flags call the extension.
const Name = "code"

// ConfigFile is the person's list of language servers, in the user
// config directory: {"servers": {"<language>": {"command", "args", "extensions"}}}.
const ConfigFile = "lsp.json"

const (
	// settle is how long a change waits for its file's diagnostics.
	settle = 3 * time.Second
	// maxReported bounds the problems one change reports per file.
	maxReported = 10
)

// prompt is the extension's part of the system prompt.
const prompt = `## Code

The lsp tool asks the project's language servers: where a symbol is defined (definition), where it is used (references), what it is (hover), a file's outline (symbols), symbols by name across the project (workspace_symbols), and a file's problems (diagnostics). Name the place by its line and the symbol's text on it. Prefer references to text search before renaming or changing a signature.

After each change to a file, the tool result lists the problems its language server then reports. Fix the errors your change caused before moving on. Keep each edit to the lines that change, in the file's own indentation.`

// Spec returns the extension, off by default until it has proved itself.
func Spec() extension.Spec {
	return extension.Spec{
		Name:        Name,
		Description: "language servers: definitions, references, symbols, and the problems after each change",
		New:         build,
	}
}

func build(_ context.Context, env extension.Env) (extension.Extension, error) {
	ft, err := files.New(env.Root, env.Dir, files.Through(env.Editor))
	if err != nil {
		return extension.Extension{}, err
	}
	servers, err := personal()
	if err != nil {
		// A bad list is the person's to fix; the servers found on PATH still serve.
		slog.Warn("code: language server list not used", "err", err)
	}
	// The person's list first, then each plugin's, then what is on PATH:
	// the earlier keeps a language.
	for _, list := range env.ServerLists {
		more, err := lsp.Load(list)
		if err != nil {
			slog.Warn("code: a plugin's language server list not used", "path", list, "err", err)
		}
		servers = choose(servers, more)
	}
	c := &checker{files: ft, client: lsp.New(env.Root, choose(servers, lsp.Detect()))}
	if gate := env.Permission; gate != nil {
		gate.Register(ToolName, permission.Unasked)
	}
	return extension.Extension{
		Toolset: kit.Toolset{Tools: []kit.Tool{c.tool()}, Hooks: kit.Hooks{AfterToolCall: c.afterChange}},
		Prompt:  prompt,
		Close:   func() error { return errors.Join(c.client.Close(), ft.Close()) },
	}, nil
}

// personal returns the servers in the person's list, if there is one.
func personal() ([]lsp.Server, error) {
	path, err := userconfig.Path(ConfigFile)
	if err != nil {
		return nil, err
	}
	return lsp.Load(path)
}

// checker holds what the tool and the hook share.
type checker struct {
	files  *files.Tools
	client *lsp.Client
}

// maxMessage bounds one diagnostic's message.
const maxMessage = 300

// changed is a file a call changed, as read after it.
type changed struct {
	path, shown, text string
}

// afterChange tells the servers what a change did (a failed patch may have
// written some files) and appends a successful one's problems. Every file
// is sent before any report is waited for, so servers check them together.
func (c *checker) afterChange(ctx context.Context, call kit.AfterToolCallInput) (kit.AfterToolCallResult, error) {
	if call.Result.IsError && call.Name != files.PatchName {
		return kit.AfterToolCallResult{}, nil // an edit or a write that failed changed nothing
	}
	for _, name := range files.Removed(call.Name, call.Args) {
		if abs, err := c.files.Abs(name); err == nil {
			if err := c.client.Drop(abs); err != nil {
				slog.Debug("code: drop", "file", abs, "err", err)
			}
		}
	}
	var todo []changed
	for _, name := range files.Changed(call.Name, call.Args) {
		if ctx.Err() != nil {
			return kit.AfterToolCallResult{}, nil // the run is over: start nothing more
		}
		if !c.client.Serves(name) && filepath.Ext(name) != ".go" {
			continue // nothing can say: not worth reading it
		}
		path, text, err := c.files.Text(ctx, name)
		if err != nil {
			continue // not text, or gone again: nothing to check
		}
		todo = append(todo, changed{path, c.files.Shown(path), text})
		if c.client.Serves(path) {
			if err := c.client.Sync(ctx, path, text); err != nil {
				slog.Debug("code: sync", "file", path, "err", err)
			}
		}
	}
	if call.Result.IsError {
		return kit.AfterToolCallResult{}, nil
	}
	deadline := time.Now().Add(settle)
	var reports []string
	for _, f := range todo {
		if report := c.problems(ctx, f, time.Until(deadline)); report != "" {
			reports = append(reports, report)
		}
	}
	if len(reports) == 0 {
		return kit.AfterToolCallResult{}, nil
	}
	content := call.Result.Content + "\n\n" + strings.Join(reports, "\n\n")
	return kit.AfterToolCallResult{Content: &content}, nil
}

// problems reports what is wrong in one changed file: its server's
// errors and warnings, or for Go when no server can say, the parser's.
// "" when nothing is, or nothing can say.
func (c *checker) problems(ctx context.Context, f changed, wait time.Duration) string {
	var diags []lsp.Diagnostic
	settled := true
	var err error
	if c.client.Serves(f.path) {
		diags, settled, err = c.client.Diagnostics(ctx, f.path, f.text, max(wait, 0))
	}
	if !c.client.Serves(f.path) || err != nil && filepath.Ext(f.path) == ".go" {
		diags, settled, err = parseProblems(f.path, f.text), true, nil
	}
	if err != nil {
		return fmt.Sprintf("Problems in %s could not be checked: %s", f.shown, termsafe.Line(err.Error(), maxMessage))
	}
	diags = slices.DeleteFunc(diags, func(d lsp.Diagnostic) bool { return d.Severity != "error" && d.Severity != "warning" })
	switch {
	case !settled: // what the server has may be from before the change: not shown as now
		return fmt.Sprintf("The language server had not checked %s yet; ask lsp for its diagnostics.", f.shown)
	case len(diags) > 0:
		return fmt.Sprintf("Problems in %s now:\n%s", f.shown, listDiagnostics(diags, maxReported))
	}
	return ""
}

// parseProblems is a Go file's syntax errors, as diagnostics.
func parseProblems(path, text string) []lsp.Diagnostic {
	_, err := parser.ParseFile(token.NewFileSet(), path, text, parser.AllErrors|parser.SkipObjectResolution)
	var list scanner.ErrorList
	if !errors.As(err, &list) {
		return nil
	}
	rows := strings.Split(text, "\n")
	out := make([]lsp.Diagnostic, 0, len(list))
	for _, e := range list {
		// The parser counts bytes from 1; a diagnostic counts runes from 0.
		col := e.Pos.Column - 1
		if row := e.Pos.Line - 1; row < len(rows) && col <= len(rows[row]) {
			col = utf8.RuneCountInString(rows[row][:col])
		}
		out = append(out, lsp.Diagnostic{Position: lsp.Position{Line: e.Pos.Line - 1, Column: col}, Severity: "error", Message: e.Msg, Source: "go/parser"})
	}
	return out
}

// listDiagnostics renders diagnostics one per line, 1-based, at most limit.
func listDiagnostics(diags []lsp.Diagnostic, limit int) string {
	var b strings.Builder
	for i, d := range diags[:min(len(diags), limit)] {
		if i > 0 {
			b.WriteByte('\n')
		}
		// A server's text goes to the model: one line, no control characters.
		fmt.Fprintf(&b, "  %d:%d %s: %s", d.Line+1, d.Column+1, d.Severity, termsafe.Line(d.Message, maxMessage))
		if d.Source != "" {
			fmt.Fprintf(&b, " (%s)", termsafe.Line(d.Source, maxMessage))
		}
	}
	if len(diags) > limit {
		fmt.Fprintf(&b, "\n  … %d more", len(diags)-limit)
	}
	return b.String()
}

// choose returns the person's servers, then the detected ones for the
// languages the person did not configure: a detected server for the
// same language would serve its other extensions under the same name.
func choose(personal, detected []lsp.Server) []lsp.Server {
	rest := slices.DeleteFunc(slices.Clone(detected), func(d lsp.Server) bool {
		return slices.ContainsFunc(personal, func(s lsp.Server) bool { return s.Language == d.Language })
	})
	return append(slices.Clone(personal), rest...)
}
