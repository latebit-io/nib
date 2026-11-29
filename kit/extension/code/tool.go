package code

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/internal/termsafe"
	"github.com/latebit-io/nib/kit/lsp"
)

// ToolName is the language server tool's name.
const ToolName = "lsp"

// diagnosticsWait is how long the diagnostics operation waits for a
// server that is still looking at the file.
const diagnosticsWait = 10 * time.Second

type lspArgs struct {
	Operation string `json:"operation" enum:"definition,references,hover,symbols,workspace_symbols,diagnostics" desc:"What to ask."`
	Path      string `json:"path,omitempty" desc:"The file, relative to the working directory or absolute inside the project. Needed for all but workspace_symbols, where it picks the language."`
	Line      int    `json:"line,omitempty" min:"1" desc:"The line, starting at 1, for definition, references and hover."`
	Symbol    string `json:"symbol,omitempty" desc:"The symbol's text on that line, such as a function or variable name; its first occurrence is used."`
	Column    int    `json:"column,omitempty" min:"1" desc:"The column, starting at 1, when symbol is not given."`
	Query     string `json:"query,omitempty" desc:"The name to look for, for workspace_symbols."`
}

// tool is the lsp tool.
func (c *checker) tool() kit.Tool {
	return agent.NewTool(ToolName, "Ask the project's language server about code: where a symbol is defined, where it is used, "+
		"what it is, a file's outline, symbols by name, or a file's problems. Paths and positions in answers are 1-based.", c.run)
}

func (c *checker) run(ctx context.Context, args lspArgs) (string, error) {
	if args.Operation == "workspace_symbols" {
		return c.workspaceSymbols(ctx, args)
	}
	if args.Path == "" {
		return "", errors.New("path is needed")
	}
	path, text, err := c.files.Text(ctx, args.Path)
	if err != nil {
		return "", err
	}
	switch args.Operation {
	case "symbols":
		syms, err := c.client.Symbols(ctx, path, text)
		if err != nil {
			return "", err
		}
		return c.listSymbols(syms, false), nil
	case "diagnostics":
		diags, settled, err := c.client.Diagnostics(ctx, path, text, diagnosticsWait)
		if err != nil {
			return "", err
		}
		out := "No problems."
		if len(diags) > 0 {
			out = listDiagnostics(diags, len(diags))
		}
		if !settled {
			out += "\n(the server had not finished with this version of the file; these may be older)"
		}
		return out, nil
	}
	at, err := place(text, args)
	if err != nil {
		return "", err
	}
	switch args.Operation {
	case "hover":
		h, err := c.client.Hover(ctx, path, text, at)
		if err != nil {
			return "", err
		}
		return cmp.Or(cleanLines(h), "Nothing known about that place."), nil
	case "definition":
		locs, err := c.client.Definition(ctx, path, text, at)
		if err != nil {
			return "", err
		}
		return c.listLocations(ctx, locs, "No definition found."), nil
	case "references":
		locs, err := c.client.References(ctx, path, text, at)
		if err != nil {
			return "", err
		}
		return c.listLocations(ctx, locs, "No references found."), nil
	}
	return "", fmt.Errorf("unknown operation %q", args.Operation)
}

func (c *checker) workspaceSymbols(ctx context.Context, args lspArgs) (string, error) {
	if args.Query == "" {
		return "", errors.New("query is needed")
	}
	path := ""
	if args.Path != "" {
		abs, err := c.files.Abs(args.Path) // it only picks the language
		if err != nil {
			return "", err
		}
		path = abs
	}
	syms, err := c.client.WorkspaceSymbols(ctx, args.Query, path)
	if err != nil {
		return "", err
	}
	return c.listSymbols(syms, true), nil
}

// place finds the position a call names: its line, and the symbol on
// it (the occurrence nearest column, when both are given), the column
// given, or the line's first text.
func place(text string, args lspArgs) (lsp.Position, error) {
	if args.Line < 1 {
		return lsp.Position{}, errors.New("line is needed, starting at 1")
	}
	rows := strings.Split(text, "\n")
	if args.Line > len(rows) {
		return lsp.Position{}, fmt.Errorf("the file has %d lines", len(rows))
	}
	row := strings.TrimRight(rows[args.Line-1], "\r")
	at := lsp.Position{Line: args.Line - 1}
	switch {
	case args.Symbol != "":
		found := occurrences(row, args.Symbol)
		if len(found) == 0 {
			return lsp.Position{}, fmt.Errorf("%q is not on line %d, which reads: %s", args.Symbol, args.Line, strings.TrimSpace(row))
		}
		at.Column = found[0]
		if args.Column > 0 {
			at.Column = slices.MinFunc(found, func(a, b int) int { return cmp.Compare(abs(a-args.Column+1), abs(b-args.Column+1)) })
		}
	case args.Column > 0:
		at.Column = min(args.Column-1, utf8.RuneCountInString(row))
	default:
		at.Column = utf8.RuneCountInString(row) - utf8.RuneCountInString(strings.TrimLeftFunc(row, unicode.IsSpace))
	}
	return at, nil
}

// occurrences returns the rune columns where symbol stands on its own in
// row (so "id" is not found in "width"), or anywhere when it never does.
func occurrences(row, symbol string) []int {
	ident := func(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
	var whole, anywhere []int
	for i := 0; ; {
		j := strings.Index(row[i:], symbol)
		if j < 0 {
			break
		}
		start, end := i+j, i+j+len(symbol)
		before, _ := utf8.DecodeLastRuneInString(row[:start])
		after, _ := utf8.DecodeRuneInString(row[end:])
		col := utf8.RuneCountInString(row[:start])
		anywhere = append(anywhere, col)
		if (start == 0 || !ident(before)) && (end == len(row) || !ident(after)) {
			whole = append(whole, col)
		}
		i = start + 1
	}
	if len(whole) > 0 {
		return whole
	}
	return anywhere
}

// abs is the distance from zero.
func abs(n int) int { return max(n, -n) }

// listLocations renders locations one per line with the line's text,
// when the file is the project's.
func (c *checker) listLocations(ctx context.Context, locs []lsp.Location, none string) string {
	if len(locs) == 0 {
		return none
	}
	texts := map[string][]string{} // a file read once for all its locations
	var b strings.Builder
	for i, l := range locs {
		if i > 0 {
			b.WriteByte('\n')
		}
		shown := c.files.Shown(l.Path)
		fmt.Fprintf(&b, "%s:%d:%d", shown, l.Line+1, l.Column+1)
		rows, read := texts[l.Path]
		if !read {
			if _, text, err := c.files.Text(ctx, shown); err == nil {
				rows = strings.Split(text, "\n")
			}
			texts[l.Path] = rows
		}
		if l.Line < len(rows) {
			fmt.Fprintf(&b, "  %s", strings.TrimSpace(rows[l.Line]))
		}
	}
	return b.String()
}

// listSymbols renders symbols one per line: an outline indented by
// depth, or workspace symbols with where each is.
func (c *checker) listSymbols(syms []lsp.Symbol, where bool) string {
	if len(syms) == 0 {
		return "No symbols found."
	}
	var b strings.Builder
	for i, s := range syms {
		if i > 0 {
			b.WriteByte('\n')
		}
		// A server's names go to the model: one line each, no control characters.
		fmt.Fprintf(&b, "%s%s %s", strings.Repeat("  ", s.Depth), s.Kind, termsafe.Line(s.Name, maxMessage))
		if s.Container != "" {
			fmt.Fprintf(&b, " (in %s)", termsafe.Line(s.Container, maxMessage))
		}
		if where {
			fmt.Fprintf(&b, "  %s:%d", c.files.Shown(s.Path), s.Line+1)
		} else {
			fmt.Fprintf(&b, "  line %d", s.Line+1)
		}
	}
	return b.String()
}

// cleanLines is a server's multi-line text with control characters
// made spaces line by line, newlines kept.
func cleanLines(text string) string {
	var out []string
	for l := range strings.Lines(strings.TrimSpace(text)) {
		out = append(out, termsafe.Text(strings.TrimRight(l, "\r\n")))
	}
	return strings.Join(out, "\n")
}
