package llm

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// hiddenKey stands for a credential in an error's text.
const hiddenKey = "[key]"

// minHiddenKey is the shortest credential hidden, in bytes.
const minHiddenKey = 8

// sentKeys are the credentials a request carried.
type sentKeys []string

// keysOf reads req's credentials from its headers.
func keysOf(req *http.Request) sentKeys {
	var keys sentKeys
	for name, values := range req.Header {
		name = strings.ToLower(name)
		signIn := strings.Contains(name, "authorization")
		if !signIn && !strings.Contains(name, "key") && !strings.Contains(name, "token") {
			continue
		}
		for _, key := range values {
			key = strings.TrimSpace(key)
			// The scheme, such as Bearer, is dropped.
			if _, credential, ok := strings.Cut(key, " "); ok && signIn {
				key = strings.TrimSpace(credential)
			}
			if len(key) >= minHiddenKey {
				keys = append(keys, key)
			}
		}
	}
	return keys
}

// hiddenError words err without the keys in its text.
type hiddenError struct {
	text string
	err  error
}

// Error returns the text without keys.
func (e *hiddenError) Error() string { return e.text }

// Unwrap returns the error as it was, keys included.
func (e *hiddenError) Unwrap() error { return e.err }

// hide words err without keys, changing typed errors in place.
func (k sentKeys) hide(err error) error {
	if e, ok := errors.AsType[*AuthError](err); ok {
		e.Code, e.Message = k.strip(e.Code), k.strip(e.Message)
		return err
	}
	if e, ok := errors.AsType[*StatusError](err); ok {
		e.Code, e.Detail = k.strip(e.Code), k.strip(e.Detail)
		return err
	}
	if e, ok := errors.AsType[*StreamError](err); ok {
		e.Code, e.Detail, e.class = k.strip(e.Code), k.strip(e.Detail), k.strip(e.class)
		return err
	}
	if text := k.strip(err.Error()); text != err.Error() {
		return &hiddenError{text: text, err: err}
	}
	return err
}

// strip replaces keys in text, also escaped or cut short.
func (k sentKeys) strip(text string) string {
	for _, key := range k {
		parts := strings.Split(text, cutMark)
		for i, part := range parts {
			parts[i] = withoutKey(part, key)
		}
		text = strings.Join(parts, cutMark)
	}
	return text
}

// withoutKey replaces key in text; the end may cut it.
func withoutKey(text, key string) string {
	var out strings.Builder
	for text != "" {
		if n := keyLen(text, key); n > 0 {
			out.WriteString(hiddenKey)
			text = text[n:]
			continue
		}
		out.WriteByte(text[0])
		text = text[1:]
	}
	return out.String()
}

// keyLen returns key's length at text's start, else 0.
func keyLen(text, key string) int {
	at := 0
	for i := range len(key) {
		if at == len(text) && i >= minHiddenKey {
			return at
		}
		n := charLen(text[at:], key[i])
		if n == 0 {
			return 0
		}
		at += n
	}
	return at
}

// charLen returns c's length at text's start, also when escaped.
func charLen(text string, c byte) int {
	switch {
	case text == "":
		return 0
	case text[0] == c:
		return 1
	case text[0] != '\\' && text[0] != '%':
		return 0
	}
	for _, escaped := range []string{fmt.Sprintf(`\u%04x`, c), fmt.Sprintf("%%%02x", c), `\` + string(rune(c))} {
		// An escape cut short by the end counts as well.
		n := min(len(text), len(escaped))
		if strings.EqualFold(text[:n], escaped[:n]) {
			return n
		}
	}
	return 0
}
