// Package files provides the file tools (read, write, edit, glob,
// list) confined to one directory tree. Confinement is [os.Root]'s:
// no path or symlink reaches outside the root.
package files

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit/editor"
	"github.com/latebit-io/nib/kit/internal/filecap"
	"github.com/latebit-io/nib/kit/internal/picture"
)

// maxReadBytes caps one file read into the conversation.
const maxReadBytes = 256 << 10

// maxReplyBytes caps the text one read returns. A whole file at the
// read cap would cost tens of thousands of tokens on every later turn.
const maxReplyBytes = 64 << 10

// maxWriteBytes caps the size of a file a tool call may produce.
const maxWriteBytes = 1 << 20

// maxMatches caps a glob or directory listing.
const maxMatches = 500

// maxWalked bounds the entries one glob visits, so a huge tree cannot
// stall a call.
const maxWalked = 50_000

// The tools' names.
const (
	ReadName  = "read_file"
	WriteName = "write_file"
	EditName  = "edit_file"
	GlobName  = "glob"
	ListName  = "list_dir"
	PatchName = "apply_patch"
)

// Changed returns the files a successful call of tool left with new
// content: the path an edit or a write names, a patch's added, updated
// and moved-to files. Nil for any other tool, or arguments that do not parse.
func Changed(tool, args string) []string {
	switch tool {
	case EditName, WriteName:
		if p := PathOf(args); p != "" {
			return []string{p}
		}
	case PatchName:
		changed, _, _ := patchFiles(args)
		return changed
	}
	return nil
}

// Removed returns the files a call of tool would leave gone: a patch's
// deleted files and those it moves away. Nil for any other tool.
func Removed(tool, args string) []string {
	if tool != PatchName {
		return nil
	}
	_, removed, _ := patchFiles(args)
	return removed
}

// Tools is the file tools over one root. Close it when the session ends.
type Tools struct {
	root *os.Root
	// base is the working directory relative to the root; relative
	// paths in tool calls resolve against it.
	base string
	// editor, when set, is where text is read and written. Finding
	// files (glob, list, search) and deleting them stay on the disk.
	editor editor.Files
}

// Option adjusts the tools [New] returns.
type Option func(*Tools)

// Through reads and writes text through e, an editor that has the
// files open, so what the person has not saved is seen. The tools still
// decide what may be reached. Nil leaves them on the disk.
func Through(e editor.Files) Option {
	return func(t *Tools) { t.editor = e }
}

// editorTimeout bounds one read or write through an editor, on top of
// the tool call's own context: an editor that hangs ends the call.
const editorTimeout = 30 * time.Second

// New returns file tools confined to root. Relative paths in calls
// resolve against dir, the working directory, which must be root or
// inside it.
func New(root, dir string, opts ...Option) (*Tools, error) {
	base, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(base) {
		return nil, fmt.Errorf("files: working directory %s is not inside %s", dir, root)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("files: %w", err)
	}
	t := &Tools{root: r, base: base}
	for _, opt := range opts {
		opt(t)
	}
	return t, nil
}

// Close releases the root directory handle.
func (t *Tools) Close() error { return t.root.Close() }

// Tools returns the five tools, in a stable order.
func (t *Tools) Tools() []agent.Tool {
	return []agent.Tool{
		agent.NewResultTool(ReadName, "Read a text file. Returns its lines prefixed with line numbers. "+
			"Use offset and limit for a large file. An image (PNG, JPEG, GIF, WebP) is returned as a picture to look at.", t.readAny),
		agent.NewTool(WriteName, "Create a file or replace its whole content, creating parent directories. "+
			"To change part of an existing file, use edit_file.", t.write),
		agent.NewTool(EditName, "Replace an exact string in a file. old_string must match the file exactly, "+
			"whitespace included, and occur once unless replace_all is set. Read the file first, and copy "+
			"old_string without read_file's line numbers.", t.edit),
		agent.NewTool(GlobName, "Find files by pattern, such as **/*.go or cmd/*/main.go. ** matches any number "+
			"of directories. Returns paths relative to the working directory. What .gitignore leaves out, .git and "+
			"node_modules are skipped, except in a directory named by path.", t.glob),
		agent.NewTool(ListName, "List a directory's entries. Directories end with a slash.", t.list),
	}
}

// rel turns a path from a tool call into one relative to the root.
// An absolute path must lie inside the root.
func (t *Tools) rel(name string) (string, error) {
	if name == "" {
		return "", errors.New("path is empty")
	}
	p := filepath.FromSlash(name)
	if filepath.IsAbs(p) {
		r, err := filepath.Rel(t.root.Name(), p)
		if err != nil {
			return "", fmt.Errorf("%s is outside the project", name)
		}
		p = r
	} else {
		p = filepath.Join(t.base, p)
	}
	if !filepath.IsLocal(p) {
		return "", fmt.Errorf("%s is outside the project", name)
	}
	return p, nil
}

type readArgs struct {
	Path   string `json:"path" desc:"File to read, relative to the working directory or absolute inside the project."`
	Offset int    `json:"offset,omitempty" desc:"First line to return, starting at 1. Default 1." min:"1"`
	Limit  int    `json:"limit,omitempty" desc:"Number of lines to return. Default 2000." min:"1"`
}

// errBinary is a file the text reader refuses.
var errBinary = errors.New("is a binary file")

// readAny is read_file: a file that holds an image is returned as the
// picture, which the text reader refuses as binary. The name is a hint of
// which to try first; the bytes decide.
func (t *Tools) readAny(ctx context.Context, args readArgs) (agent.ToolResult, error) {
	if picture.Allowed(mime.TypeByExtension(filepath.Ext(args.Path))) {
		if res, ok, err := t.readPicture(args.Path); ok || err != nil {
			return res, err
		}
	}
	text, err := t.read(ctx, args)
	if errors.Is(err, errBinary) || errors.Is(err, filecap.ErrTooLarge) {
		// An image with an unknown name: shown if it is one, else the error stands.
		if res, ok, imgErr := t.readPicture(args.Path); ok && imgErr == nil {
			return res, nil
		}
	}
	return agent.ToolResult{Content: text}, err
}

// readPicture returns the image in a file as a result; ok is false for a
// file that does not hold one.
func (t *Tools) readPicture(name string) (res agent.ToolResult, ok bool, err error) {
	img, ok, err := t.readImage(name)
	if !ok || err != nil {
		return agent.ToolResult{}, false, err
	}
	return agent.ToolResult{
		Content: fmt.Sprintf("%s: %s, %d bytes. The picture follows.", name, img.MediaType, len(img.Data)),
		Media:   &agent.Media{Images: []llm.Image{img}},
	}, true, nil
}

// readImage reads an image file from the disk: an editor's buffers hold
// text only. ok is false for a file that does not hold an image.
func (t *Tools) readImage(name string) (img llm.Image, ok bool, err error) {
	p, err := t.rel(name)
	if err != nil {
		return llm.Image{}, false, err
	}
	data, err := filecap.ReadRoot(t.root, p, picture.MaxBytes)
	if err != nil {
		return llm.Image{}, false, err
	}
	img, err = picture.New(data)
	if errors.Is(err, picture.ErrNotImage) {
		return llm.Image{}, false, nil
	}
	return img, err == nil, err
}

// defaultReadLines is how many lines a read returns when no limit is given.
const defaultReadLines = 2000

func (t *Tools) read(ctx context.Context, args readArgs) (string, error) {
	data, err := t.readFile(ctx, args.Path)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "The file is empty.", nil
	}
	rows := lines(string(data))
	first := max(args.Offset, 1)
	if first > len(rows) {
		return "", fmt.Errorf("%s has %d lines; offset %d is past the end", args.Path, len(rows), first)
	}
	limit := args.Limit
	if limit == 0 {
		limit = defaultReadLines
	}
	last := min(first-1+limit, len(rows))
	var b strings.Builder
	for i := first - 1; i < last; i++ {
		// Always one line, then stop at the cap: the trailer says where to go on.
		if i >= first && b.Len()+len(rows[i]) > maxReplyBytes {
			last = i
			break
		}
		numberLine(&b, i+1, rows[i])
	}
	if last < len(rows) {
		fmt.Fprintf(&b, "[%d more lines; continue with offset %d]\n", len(rows)-last, last+1)
	}
	return b.String(), nil
}

// numberLine writes a line as read_file shows it: its number, a tab, the
// text. [numbered] recognises it when a model copies it into an edit.
func numberLine(b *strings.Builder, n int, text string) {
	fmt.Fprintf(b, "%6d\t%s\n", n, text)
}

// numbered matches the prefix [numberLine] writes; a blank line copied
// back may have lost its tab.
var numbered = regexp.MustCompile(`^ *(\d+)(\t|$)`)

// lines splits text into lines without their newlines.
func lines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

// unlines joins rows back into text, each ending in a newline.
func unlines(rows []string) string {
	if len(rows) == 0 {
		return ""
	}
	return strings.Join(rows, "\n") + "\n"
}

// readFile returns a regular text file's bytes, refusing one over the
// read cap or with NUL bytes, which would be noise in a conversation.
func (t *Tools) readFile(ctx context.Context, name string) ([]byte, error) {
	p, err := t.rel(name)
	if err != nil {
		return nil, err
	}
	var data []byte
	if t.editor != nil {
		data, err = t.readEditor(ctx, name, p)
	} else {
		data, err = filecap.ReadRoot(t.root, p, maxReadBytes)
	}
	if errors.Is(err, filecap.ErrTooLarge) {
		return nil, fmt.Errorf("%w; search it or read it with a shell command", err)
	}
	if err != nil {
		return nil, err
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return nil, fmt.Errorf("%s %w", name, errBinary)
	}
	return data, nil
}

// readEditor reads p, relative to the root, through the editor. It is
// asked only for what a read from the disk would reach: the file p
// resolves to, link by link, inside the project.
func (t *Tools) readEditor(ctx context.Context, name, p string) ([]byte, error) {
	final, info, err := t.target(p)
	if err != nil {
		return nil, err
	}
	// Editors differ in how they say a file is missing; the disk does not.
	if info == nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", name)
	}
	ctx, cancel := context.WithTimeout(ctx, editorTimeout)
	defer cancel()
	text, err := t.editor.ReadText(ctx, filepath.Join(t.root.Name(), final))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(text) > maxReadBytes {
		return nil, fmt.Errorf("%s: %w (%d bytes allowed)", name, filecap.ErrTooLarge, maxReadBytes)
	}
	return []byte(text), nil
}

type writeArgs struct {
	Path    string `json:"path" desc:"File to write, relative to the working directory or absolute inside the project."`
	Content string `json:"content" desc:"The complete new content of the file."`
}

func (t *Tools) write(ctx context.Context, args writeArgs) (string, error) {
	if err := t.writeFile(ctx, args.Path, args.Content); err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrote %d bytes to %s.", len(args.Content), args.Path), nil
}

// writeFile replaces name's content, creating its parent directories.
// The content is written beside the target and renamed over it, so a
// failed write leaves the old file whole. Only regular files are replaced.
func (t *Tools) writeFile(ctx context.Context, name, content string) error {
	if len(content) > maxWriteBytes {
		return fmt.Errorf("content is over the %d-byte write cap", maxWriteBytes)
	}
	p, err := t.rel(name)
	if err != nil {
		return err
	}
	p, info, err := t.target(p)
	if err != nil {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		// Opening a pipe to write blocks until something reads it.
		return fmt.Errorf("%s is not a regular file", name)
	}
	dir := filepath.Dir(p)
	if err := t.root.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if t.editor != nil {
		ctx, cancel := context.WithTimeout(ctx, editorTimeout)
		defer cancel()
		return t.editor.WriteText(ctx, filepath.Join(t.root.Name(), p), content)
	}
	tmp := filepath.Join(dir, "."+filepath.Base(p)+".nib-"+rand.Text()[:8])
	err = t.writeNew(tmp, content, info)
	if err == nil {
		err = t.root.Rename(tmp, p)
	}
	if err != nil {
		_ = t.root.Remove(tmp) // best effort; the error above is the one to report
		return err
	}
	return nil
}

// maxLinkHops bounds how many links a write follows to its target.
const maxLinkHops = 8

// target resolves p, link by link, to the file a write replaces; info
// is nil when nothing exists there yet. It walks one component at a time
// as the filesystem does: ".." after a linked directory leaves its target.
func (t *Tools) target(p string) (string, fs.FileInfo, error) {
	pending := strings.Split(filepath.ToSlash(p), "/")
	var resolved []string // free of links, so ".." can drop its last part
	missing := false      // a component did not exist; nothing after it can
	for hops := 0; len(pending) > 0; {
		part := pending[0]
		pending = pending[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if len(resolved) == 0 {
				return "", nil, fmt.Errorf("%s is outside the project", p)
			}
			// The kernel cannot step back out of what is not there.
			if missing {
				return "", nil, fmt.Errorf("%s: %s does not exist", p, filepath.Join(resolved...))
			}
			resolved = resolved[:len(resolved)-1]
			continue
		}
		cur := filepath.Join(filepath.Join(resolved...), part)
		info, err := t.root.Lstat(cur)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", nil, err
		}
		if err != nil {
			missing = true
			resolved = append(resolved, part)
			continue
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			// Only a directory can have anything after it, ".." included.
			if len(pending) > 0 && !info.IsDir() {
				return "", nil, fmt.Errorf("%s is not a directory", cur)
			}
			resolved = append(resolved, part)
			continue
		}
		if hops++; hops > maxLinkHops {
			return "", nil, fmt.Errorf("%s: too many links", p)
		}
		link, err := t.root.Readlink(cur)
		if err != nil {
			return "", nil, err
		}
		if filepath.IsAbs(link) {
			return "", nil, fmt.Errorf("%s links to an absolute path", cur)
		}
		// The link's text takes the place of the component it replaces.
		pending = append(strings.Split(filepath.ToSlash(link), "/"), pending...)
	}
	if len(resolved) == 0 {
		return "", nil, fmt.Errorf("%s is the project directory", p)
	}
	final := filepath.Join(resolved...)
	info, err := t.root.Lstat(final)
	if errors.Is(err, fs.ErrNotExist) {
		return final, nil, nil
	}
	return final, info, err
}

// writeNew creates name with content. Replacing a file keeps that
// file's mode exactly; a new file gets 0644 less the process umask.
func (t *Tools) writeNew(name, content string, replaces fs.FileInfo) error {
	perm := fs.FileMode(0o644)
	if replaces != nil {
		perm = replaces.Mode().Perm()
	}
	f, err := t.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	// Chmod only to restore an existing mode: on a new file it would
	// undo the umask and could make a private file readable by others.
	if err == nil && replaces != nil {
		err = f.Chmod(perm)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

type globArgs struct {
	Pattern string `json:"pattern" desc:"Slash-separated pattern, relative to the directory searched. ** matches any number of directories."`
	Path    string `json:"path,omitempty" desc:"Directory to search. Default: the working directory."`
}

func (t *Tools) glob(ctx context.Context, args globArgs) (string, error) {
	pattern, err := segments(path.Clean(args.Pattern))
	if err != nil {
		return "", fmt.Errorf("pattern %q: %w", args.Pattern, err)
	}
	deep := slices.Contains(pattern, "**")
	start, err := t.rel(cmp.Or(args.Path, "."))
	if err != nil {
		return "", err
	}
	var matches []string
	walked, cut := 0, false
	ignored := t.walkFrom(filepath.ToSlash(start))
	err = fs.WalkDir(t.root.FS(), filepath.ToSlash(start), func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			// An unreadable directory is skipped; the rest still match.
			return fs.SkipDir
		}
		if walked++; walked > maxWalked || ctx.Err() != nil {
			cut = true
			return fs.SkipAll
		}
		below, err := filepath.Rel(start, filepath.FromSlash(name))
		if err != nil {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(below), "/")
		if d.IsDir() {
			// Without **, nothing below the pattern's depth can match.
			if (!deep && below != "." && len(parts) >= len(pattern)) || ignored.skip(name, d) {
				return fs.SkipDir
			}
			return nil
		}
		if !match(pattern, parts) || ignored.skip(name, d) {
			return nil
		}
		// Relative to the working directory, as every other tool reads paths.
		if shown, err := filepath.Rel(t.base, filepath.FromSlash(name)); err == nil {
			matches = append(matches, filepath.ToSlash(shown))
		}
		// One more than is shown is enough to say there are more.
		if len(matches) > maxMatches {
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(matches) == 0 && !cut {
		return "No files match.", nil
	}
	return listing(matches, cut), nil
}

// segments splits a slash-separated pattern for [match], adjacent **
// folded into one (they match the same paths and cost a search each),
// and checks each segment's syntax.
func segments(pattern string) ([]string, error) {
	out := slices.CompactFunc(strings.Split(pattern, "/"), func(a, b string) bool { return a == "**" && b == "**" })
	for _, s := range out {
		if _, err := path.Match(s, ""); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// match reports whether the path segments match the pattern segments.
// A ** segment matches zero or more whole segments. The work is bounded
// by pattern length times path length, whatever the pattern.
func match(pattern, name []string) bool {
	// reach[j] says the pattern so far matches the first j segments.
	reach := make([]bool, len(name)+1)
	reach[0] = true
	for _, segment := range pattern {
		next := make([]bool, len(name)+1)
		if segment == "**" {
			reached := false
			for j := range reach {
				reached = reached || reach[j]
				next[j] = reached
			}
		} else {
			for j, part := range name {
				if reach[j] {
					// The pattern's syntax was checked before the walk.
					next[j+1], _ = path.Match(segment, part)
				}
			}
		}
		reach = next
	}
	return reach[len(name)]
}

type listArgs struct {
	Path string `json:"path,omitempty" desc:"Directory to list. Default: the working directory."`
}

func (t *Tools) list(_ context.Context, args listArgs) (string, error) {
	p, err := t.rel(cmp.Or(args.Path, "."))
	if err != nil {
		return "", err
	}
	entries, err := fs.ReadDir(t.root.FS(), filepath.ToSlash(p))
	if err != nil {
		return "", err
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() {
			n += "/"
		}
		names = append(names, n)
	}
	if len(names) == 0 {
		return "The directory is empty.", nil
	}
	return listing(names, false), nil
}

// listing renders names sorted, one per line, the first maxMatches of
// them. cut says the search itself stopped early.
func listing(names []string, cut bool) string {
	slices.Sort(names)
	shown := names[:min(len(names), maxMatches)]
	var note string
	switch {
	case len(names) > maxMatches:
		note = fmt.Sprintf("[more exist than the %d shown; narrow the pattern or path]", maxMatches)
	case cut:
		// A partial walk shows only that some entries were not looked at.
		note = "[the search stopped before the end; narrow the pattern or path]"
	}
	return strings.Join(slices.DeleteFunc(slices.Concat(shown, []string{note}), func(s string) bool { return s == "" }), "\n")
}

// Text returns the absolute path and the content of a text file named as
// a tool call names it, read as read_file reads it.
func (t *Tools) Text(ctx context.Context, name string) (path, text string, err error) {
	if path, err = t.Abs(name); err != nil {
		return "", "", err
	}
	data, err := t.readFile(ctx, name)
	if err != nil {
		return "", "", err
	}
	return path, string(data), nil
}

// Abs returns the absolute path of a file named as a tool call names it,
// which must be inside the project.
func (t *Tools) Abs(name string) (string, error) {
	p, err := t.rel(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(t.root.Name(), p), nil
}

// Shown returns an absolute path as the tools show paths: relative to
// the working directory when it is inside the project, else as it is.
func (t *Tools) Shown(path string) string {
	p, err := t.rel(path)
	if err != nil {
		return path
	}
	shown, err := filepath.Rel(t.base, p)
	if err != nil {
		return path
	}
	return filepath.ToSlash(shown)
}

// PathOf returns the path a file tool's call names, or "" when the
// arguments do not parse: for policies that look at a call before it runs.
func PathOf(args string) string {
	var call struct {
		Path string `json:"path"`
	}
	if json.Unmarshal([]byte(args), &call) != nil {
		return ""
	}
	return call.Path
}

// Resolve returns the file a call's path reaches from dir, relative to
// root and slash-separated. It is found as a write finds its file, link
// by link, so a grant judged on it holds for the write too.
func Resolve(root, dir, name string) (string, error) {
	t, err := New(root, dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = t.Close() }() // a directory handle only read from
	return t.resolve(name)
}

// resolve is [Resolve] over an open root.
func (t *Tools) resolve(name string) (string, error) {
	p, err := t.rel(name)
	if err != nil {
		return "", err
	}
	if p == "." {
		return ".", nil
	}
	final, _, err := t.target(p)
	if err != nil {
		return "", err
	}
	return filepath.ToSlash(final), nil
}
