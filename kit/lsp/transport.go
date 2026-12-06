// Package lsp is a Language Server Protocol client.
package lsp

import (
	"io"

	"github.com/latebit-io/nib/kit/internal/jsonrpc"
)

// newConn returns a JSON-RPC connection with Content-Length framing.
func newConn(r io.ReadCloser, w io.WriteCloser) *jsonrpc.Conn {
	return jsonrpc.New(r, w, jsonrpc.Options{Name: "lsp", Framing: jsonrpc.Headers})
}
