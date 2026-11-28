package lsp

import (
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/latebit-io/nib/kit/internal/filecap"
)

// Server says how to start a language server and which files it serves.
type Server struct {
	// Language is the protocol's language identifier, such as "go".
	Language string `json:"-"`
	// Command is the program; Args its arguments.
	Command string   `json:"command"`
	Args    []string `json:"args,omitempty"`
	// Extensions are the file extensions it serves, dot included.
	Extensions []string `json:"extensions"`
}

// known are the servers looked for on PATH.
var known = []Server{
	{Language: "go", Command: "gopls", Extensions: []string{".go"}},
	{Language: "rust", Command: "rust-analyzer", Extensions: []string{".rs"}},
	{Language: "typescript", Command: "typescript-language-server", Args: []string{"--stdio"}, Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs"}},
	{Language: "c", Command: "clangd", Extensions: []string{".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh"}},
	{Language: "lua", Command: "lua-language-server", Extensions: []string{".lua"}},
}

// Detect returns the known servers whose command is on PATH.
func Detect() []Server {
	var found []Server
	for _, s := range known {
		if _, err := exec.LookPath(s.Command); err == nil {
			found = append(found, s)
		}
	}
	return found
}

// maxConfigBytes caps a server list.
const maxConfigBytes = 64 << 10

// Load reads a server list, {"servers": {"<language>": {...}}}, from
// path; a missing file is an empty list. Its servers come before the
// detected ones, so a person's choice wins for a language or extension.
func Load(path string) ([]Server, error) {
	var file struct {
		Servers map[string]Server `json:"servers"`
	}
	if _, err := filecap.ReadJSON(path, maxConfigBytes, "lsp config", &file); err != nil {
		return nil, fmt.Errorf("lsp: %w", err)
	}
	var out []Server
	for _, lang := range slices.Sorted(maps.Keys(file.Servers)) {
		s := file.Servers[lang]
		s.Language = lang
		if s.Command == "" || len(s.Extensions) == 0 {
			return nil, fmt.Errorf("lsp: %s: server %s needs a command and extensions", path, lang)
		}
		out = append(out, s)
	}
	return out, nil
}

// languageIDs are the protocol's identifiers for extensions a server
// serves under another language's name, such as TypeScript's for JSX.
var languageIDs = map[string]string{
	".js": "javascript", ".mjs": "javascript", ".cjs": "javascript", ".jsx": "javascriptreact", ".tsx": "typescriptreact",
	".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp", ".hpp": "cpp", ".hh": "cpp",
}

// languageID is the identifier a file opens with on server s.
func languageID(s Server, path string) string {
	if id, ok := languageIDs[strings.ToLower(filepath.Ext(path))]; ok {
		return id
	}
	return s.Language
}

// serverFor returns the first server that serves path's extension.
func serverFor(servers []Server, path string) (Server, bool) {
	ext := strings.ToLower(filepath.Ext(path))
	i := slices.IndexFunc(servers, func(s Server) bool { return slices.Contains(s.Extensions, ext) })
	if i < 0 {
		return Server{}, false
	}
	return servers[i], true
}
