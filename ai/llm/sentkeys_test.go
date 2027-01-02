package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
)

// secretKey is a made-up credential with characters JSON may escape.
const secretKey = "sk-secret/abc+0123456789=="

// TestStream_ErrorsHideTheKey checks every adapter's errors against repeated keys.
func TestStream_ErrorsHideTheKey(t *testing.T) {
	t.Parallel()

	adapters := []struct {
		name string
		mk   func(url string) Provider
	}{
		{"chat completions", func(url string) Provider { return NewAgentAPI(url, "m", StaticKeyAuth(secretKey), false, "") }},
		{"anthropic", func(url string) Provider { return NewAnthropicAPI(url, "m", AnthropicKeyAuth(secretKey), false, "") }},
		{"responses", func(url string) Provider { return NewResponsesAPI(url, "m", StaticKeyAuth(secretKey), "") }},
	}
	object := fmt.Sprintf(`{"type":"error","error":{"type":"kind %[1]s","code":"code %[1]s","param":"at %[1]s","message":"bad key %[1]s given"}}`, secretKey)
	answers := []struct {
		name   string
		status int
		body   string
	}{
		{"error object", http.StatusBadRequest, object},
		{"sign-in refused", http.StatusUnauthorized, object},
		{"error text", http.StatusForbidden, fmt.Sprintf(`{"error":"bad key %s"}`, secretKey)},
		{"type alone", http.StatusBadRequest, fmt.Sprintf(`{"error":{"type":%q}}`, secretKey)},
		{"plain text", http.StatusBadGateway, "Authorization: Bearer " + secretKey + " refused"},
		{"escaped slash", http.StatusBadRequest, `{"detail":"bad key ` + strings.ReplaceAll(secretKey, "/", `\/`) + `"}`},
		{"escaped plus", http.StatusBadRequest, `{"error":{"message":"bad key ` + strings.ReplaceAll(secretKey, "+", `\u002b`) + `"}}`},
		{"escaped in plain text", http.StatusBadRequest, `{"detail":"bad key ` + strings.NewReplacer("+", `\u002B`, "/", `\u002f`, "=", `\u003D`).Replace(secretKey) + ` given"}`},
		{"escaped in a URL", http.StatusBadRequest, "GET /?key=" + url.QueryEscape(secretKey) + " refused"},
		{"cut in an escape", http.StatusBadGateway, strings.Repeat(" ", 2048-17) + strings.ReplaceAll(secretKey, "+", `\u002b`)},
		{"cut by the detail limit", http.StatusBadGateway, strings.Repeat("x", maxErrorDetailBytes-20) + secretKey},
		{"cut by the body limit", http.StatusBadGateway, strings.Repeat(" ", 2048-20) + secretKey},
		{"in the stream", http.StatusOK, "event: error\ndata: " + object + "\n\n"},
	}
	for _, adapter := range adapters {
		for _, answer := range answers {
			t.Run(adapter.name+"/"+answer.name, func(t *testing.T) {
				t.Parallel()

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(answer.status)
					_, _ = io.WriteString(w, answer.body) // write result dropped
				}))
				defer srv.Close()

				ch, err := adapter.mk(srv.URL).Stream(context.Background(), []Message{{Role: "user", Content: "x"}}, nil)
				if err == nil {
					last, _ := terminalOf(t, collectStream(ch))
					err = last.Err
				}
				if err == nil {
					t.Fatal("no error")
				}
				if text := fmt.Sprintf("%v %+v", err, err); strings.Contains(text, "secret") {
					t.Errorf("error = %s; want no key", text)
				}
				for _, field := range textsOf(err) {
					if strings.Contains(field, "secret") {
						t.Errorf("a field of %T holds %q; want no key", err, field)
					}
				}
				if !strings.Contains(err.Error(), hiddenKey) && answer.name != "type alone" {
					t.Errorf("error = %v; want %s in the key's place", err, hiddenKey)
				}
			})
		}
	}
}

// TestStream_RedirectHidesTheKey checks refused redirects that repeat the key.
func TestStream_RedirectHidesTheKey(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://other.invalid/?key="+url.QueryEscape(secretKey), http.StatusTemporaryRedirect)
	}))
	defer srv.Close()

	ctx := context.Background()
	chat := NewAgentAPI(srv.URL, "m", StaticKeyAuth(secretKey+" "), false, "")
	anthropic := NewAnthropicAPI(srv.URL, "m", AnthropicKeyAuth(secretKey), false, "")
	codex := NewCodexAPI("m", StaticKeyAuth(secretKey), "")
	codex.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("bad header %s", secretKey)
	})}
	calls := map[string]func() error{
		"stream":           func() error { _, err := chat.Stream(ctx, []Message{{Role: "user", Content: "x"}}, nil); return err },
		"chat models":      func() error { _, err := chat.ListModels(ctx); return err },
		"anthropic models": func() error { _, err := anthropic.ListModels(ctx); return err },
		"codex models":     func() error { _, err := codex.ListModels(ctx); return err },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			err := call()
			if err == nil || strings.Contains(err.Error(), "secret") || !strings.Contains(err.Error(), hiddenKey) {
				t.Errorf("error = %v; want one with %s in the key's place", err, hiddenKey)
			}
			if _, ok := errors.AsType[*url.Error](err); !ok {
				t.Errorf("error = %T; want the request's failure kept", err)
			}
		})
	}
}

// TestCodexAPI_ListModelsHidesTheKey checks a refused sign-in's texts.
func TestCodexAPI_ListModelsHidesTheKey(t *testing.T) {
	t.Parallel()

	c := NewCodexAPI("m", StaticKeyAuth(secretKey), "")
	c.client = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		body := fmt.Sprintf(`{"error":{"code":"no","message":"bad token %s"}}`, secretKey)
		return &http.Response{StatusCode: http.StatusUnauthorized, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	_, err := c.ListModels(context.Background())
	if e, ok := errors.AsType[*AuthError](err); !ok || e.Message != "bad token "+hiddenKey {
		t.Errorf("error = %v; want an AuthError with %s in the key's place", err, hiddenKey)
	}
}

// textsOf returns the provider texts of a typed error.
func textsOf(err error) []string {
	if e, ok := errors.AsType[*AuthError](err); ok {
		return []string{e.Code, e.Message}
	}
	if e, ok := errors.AsType[*StatusError](err); ok {
		return []string{e.Code, e.Detail}
	}
	if e, ok := errors.AsType[*StreamError](err); ok {
		return []string{e.Code, e.Detail, e.class}
	}
	return nil
}

// TestKeysOf checks which headers count as credentials.
func TestKeysOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, header, value string
		want                sentKeys
	}{
		{"bearer", "Authorization", "Bearer abcdefgh1", sentKeys{"abcdefgh1"}},
		{"without a scheme", "Authorization", "abcdefgh1", sentKeys{"abcdefgh1"}},
		{"key header", "X-Goog-Api-Key", "abcdefgh1", sentKeys{"abcdefgh1"}},
		{"token header", "X-Auth-Token", "abcdefgh1", sentKeys{"abcdefgh1"}},
		{"blank after a key", "X-Api-Key", "abcdefgh1 ", sentKeys{"abcdefgh1"}},
		{"blanks around a bearer", "Authorization", "Bearer  abcdefgh1 ", sentKeys{"abcdefgh1"}},
		{"blank in a key", "X-Api-Key", "abcd efgh1", sentKeys{"abcd efgh1"}},
		{"placeholder", "Authorization", "Bearer x", nil},
		{"other header", "Content-Type", "application/json", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req := &http.Request{Header: http.Header{}}
			req.Header.Set(tc.header, tc.value)
			if got := keysOf(req); !slices.Equal(got, tc.want) {
				t.Errorf("keysOf = %q; want %q", got, tc.want)
			}
		})
	}
}

// TestSentKeys_Hide checks texts of errors without a provider type.
func TestSentKeys_Hide(t *testing.T) {
	t.Parallel()

	keys := sentKeys{"abcdefgh1234"}
	cause := errors.New("connection reset")
	if err := keys.hide(cause); !errors.Is(err, cause) {
		t.Errorf("hide = %v; want the same error", err)
	}
	if err := keys.hide(fmt.Errorf("key abcdefgh1234: %w", cause)); !errors.Is(err, cause) || err.Error() != "key [key]: connection reset" {
		t.Errorf("hide = %v; want the cause kept", err)
	}
	busy := &StatusError{Provider: "abcdefgh1234", StatusCode: http.StatusTooManyRequests}
	if err := keys.hide(busy); !IsTemporary(err) {
		t.Errorf("hide = %T; want a temporary error", err)
	}
	tests := []struct{ text, want string }{
		{"response incomplete: abcdefgh1234", "response incomplete: [key]"},
		{"abcdefgh1234 and abcdefgh1234", "[key] and [key]"},
		{"code abcdefgh12…: message", "code [key]…: message"},
		{"only abcdefgh", "only [key]"},
		{"a start abcdefg", "a start abcdefg"},
		{"é abcdefgh1234é", "é [key]é"},
		{`100% of \\n`, `100% of \\n`},
		{"abcdefgh12 in the middle", "abcdefgh12 in the middle"},
	}
	for _, tc := range tests {
		if got := keys.hide(errors.New(tc.text)).Error(); got != tc.want {
			t.Errorf("hide(%q) = %q; want %q", tc.text, got, tc.want)
		}
	}
}
