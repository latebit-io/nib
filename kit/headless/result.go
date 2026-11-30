package headless

import (
	"encoding/json"
	"io"
)

// WriteJSON encodes the result as indented JSON to w.
func (r *Result) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}
