package jsonrpc

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// maxHeaderSize bounds the header lines before a body.
const maxHeaderSize = 64 << 10

// Framing says where one message ends and the next begins.
type Framing interface {
	// read returns the next message's body.
	read(r *bufio.Reader, max int) ([]byte, error)
	// frame returns body as the wire carries it.
	frame(body []byte) []byte
}

// Headers is LSP's base protocol: a Content-Length header, a blank
// line, the body.
var Headers Framing = headers{}

// Lines is one message per line, as ACP and MCP have it over stdio.
var Lines Framing = lines{}

type headers struct{}

func (headers) frame(body []byte) []byte {
	return append([]byte("Content-Length: "+strconv.Itoa(len(body))+"\r\n\r\n"), body...)
}

func (headers) read(r *bufio.Reader, max int) ([]byte, error) {
	length, header := -1, 0
	for {
		// ReadSlice stops at the buffer's size, so a line with no end
		// cannot grow past the cap the way ReadString would.
		raw, err := r.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			return nil, fmt.Errorf("a header line over %d bytes", r.Size())
		}
		if err != nil {
			return nil, err
		}
		if header += len(raw); header > maxHeaderSize {
			return nil, fmt.Errorf("headers over %d bytes", maxHeaderSize)
		}
		line := strings.TrimRight(string(raw), "\r\n")
		if line == "" {
			break
		}
		if v, ok := strings.CutPrefix(line, "Content-Length:"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if err != nil {
				return nil, fmt.Errorf("Content-Length %q: %w", v, err)
			}
			length = n
		}
	}
	if length < 0 || length > max {
		return nil, fmt.Errorf("Content-Length %d is missing or over %d", length, max)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(r, body); err != nil {
		return nil, fmt.Errorf("body: %w", err)
	}
	return body, nil
}

type lines struct{}

func (lines) frame(body []byte) []byte { return append(body, '\n') }

func (lines) read(r *bufio.Reader, max int) ([]byte, error) {
	for {
		var line []byte
		for {
			// ReadSlice returns what fits its buffer: a long line comes in
			// parts, counted against the cap as they are joined.
			part, err := r.ReadSlice('\n')
			line = append(line, part...)
			// Room for the line's own end, CRLF at most: it is not the message.
			if len(line) > max+len("\r\n") {
				return nil, fmt.Errorf("a line over %d bytes", max)
			}
			if err == nil {
				break
			}
			if !errors.Is(err, bufio.ErrBufferFull) {
				// A last line without its newline is not a message.
				return nil, err
			}
		}
		// A blank line between messages is not one.
		if line = bytes.TrimSpace(line); len(line) > max {
			return nil, fmt.Errorf("a line over %d bytes", max)
		} else if len(line) > 0 {
			return line, nil
		}
	}
}
