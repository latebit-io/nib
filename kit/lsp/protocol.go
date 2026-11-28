package lsp

import (
	"encoding/json"
	"net/url"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// The protocol's shapes, as far as the client uses them.

type position struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type span struct {
	Start position `json:"start"`
	End   position `json:"end"`
}

type location struct {
	URI   string `json:"uri"`
	Range span   `json:"range"`
}

// locationLink is what a server may answer definition with instead.
type locationLink struct {
	TargetURI            string `json:"targetUri"`
	TargetSelectionRange span   `json:"targetSelectionRange"`
}

type documentID struct {
	URI string `json:"uri"`
}

type positionParams struct {
	TextDocument documentID `json:"textDocument"`
	Position     position   `json:"position"`
}

type diagnostic struct {
	Range    span   `json:"range"`
	Severity int    `json:"severity,omitempty"`
	Message  string `json:"message"`
	Source   string `json:"source,omitempty"`
}

type publishParams struct {
	URI         string       `json:"uri"`
	Version     *int         `json:"version,omitempty"`
	Diagnostics []diagnostic `json:"diagnostics"`
}

// documentSymbol is the hierarchical answer to documentSymbol;
// symbolInformation the flat one, which workspace/symbol gives too.
type documentSymbol struct {
	Name           string           `json:"name"`
	Kind           int              `json:"kind"`
	SelectionRange span             `json:"selectionRange"`
	Children       []documentSymbol `json:"children,omitempty"`
}

type symbolInformation struct {
	Name          string   `json:"name"`
	Kind          int      `json:"kind"`
	Location      location `json:"location"`
	ContainerName string   `json:"containerName,omitempty"`
}

// hoverContents is a hover's contents in any of the protocol's forms: a
// string, a MarkupContent, a MarkedString or a list of them.
type hoverContents string

// UnmarshalJSON implements json.Unmarshaler.
func (h *hoverContents) UnmarshalJSON(data []byte) error {
	var parts []json.RawMessage
	if json.Unmarshal(data, &parts) != nil {
		parts = []json.RawMessage{data}
	}
	var texts []string
	for _, p := range parts {
		var s string
		if json.Unmarshal(p, &s) == nil {
			texts = append(texts, s)
			continue
		}
		var v struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(p, &v); err != nil {
			return err
		}
		texts = append(texts, v.Value)
	}
	*h = hoverContents(strings.Join(texts, "\n\n"))
	return nil
}

// symbolKinds names the protocol's SymbolKind values.
var symbolKinds = [...]string{"", "file", "module", "namespace", "package", "class", "method", "property", "field",
	"constructor", "enum", "interface", "function", "variable", "constant", "string", "number", "boolean", "array",
	"object", "key", "null", "enum member", "struct", "event", "operator", "type parameter"}

// kindName returns a SymbolKind's name.
func kindName(kind int) string {
	if kind > 0 && kind < len(symbolKinds) {
		return symbolKinds[kind]
	}
	return "symbol"
}

// fileURI and uriPath convert between paths and file URIs.
func fileURI(path string) string { return (&url.URL{Scheme: "file", Path: path}).String() }

func uriPath(uri string) string {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" {
		return uri
	}
	return u.Path
}

// encoding is how a server counts the characters of a line.
type encoding string

const (
	utf16Units encoding = "utf-16" // the protocol's default
	utf32Units encoding = "utf-32" // a rune each
	utf8Units  encoding = "utf-8"
)

// width is how many of the encoding's units r takes.
func (e encoding) width(r rune) int {
	switch e {
	case utf32Units:
		return 1
	case utf8Units:
		return utf8.RuneLen(r)
	}
	return utf16.RuneLen(r)
}

// units is how many of the server's units the first column runes of
// line take.
func (e encoding) units(line string, column int) int {
	n := 0
	for _, r := range line {
		if column == 0 {
			break
		}
		column--
		n += e.width(r)
	}
	return n
}

// runes is how many runes of line the server's first units cover.
func (e encoding) runes(line string, units int) int {
	n := 0
	for _, r := range line {
		if units <= 0 {
			break
		}
		units -= e.width(r)
		n++
	}
	return n
}
