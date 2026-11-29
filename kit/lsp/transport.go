// Package lsp is a Language Server Protocol client for an agent's tools:
// one server per language, started on first use, documents synced with
// their full text, and positions converted to the server's encoding.
package lsp

import (
	"io"

	"github.com/latebit-io/nib/kit/internal/jsonrpc"
)

// newConn is JSON-RPC over Content-Length framing, as LSP's base
// protocol has it.
func newConn(r io.ReadCloser, w io.WriteCloser) *jsonrpc.Conn {
	return jsonrpc.New(r, w, jsonrpc.Options{Name: "lsp", Framing: jsonrpc.Headers})
}
