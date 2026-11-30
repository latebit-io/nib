package budget

import (
	"testing"

	"github.com/latebit-io/nib/ai/llm"
)

func TestParseEnvCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		want    int
		wantErr bool
	}{
		{"empty is unset and disabled", "", 0, false},
		{"positive arms the cap", "10000000", 10_000_000, false},
		{"recommended value passes through", "2000000", 2_000_000, false},
		{"negative resolves to disabled", "-1", 0, false},
		{"explicit zero is disabled", "0", 0, false},
		// Non-empty + non-integer is a user error, not a silent no-op.
		{"non-numeric is an error", "lots", 0, true},
		{"trailing junk is an error", "100x", 0, true},
		{"underscore-grouped is an error", "2_000_000", 0, true},
		{"suffix notation is an error", "2m", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseEnvCap(tc.raw)
			if (err != nil) != tc.wantErr {
				t.Errorf("ParseEnvCap(%q) err = %v, wantErr %t", tc.raw, err, tc.wantErr)
			}
			if got != tc.want {
				t.Errorf("ParseEnvCap(%q) = %d, want %d", tc.raw, got, tc.want)
			}
		})
	}
}

func TestSession_AddUsage(t *testing.T) {
	t.Parallel()
	var s Session
	s.AddUsage(nil)
	if s != (Session{}) {
		t.Errorf("Session mutated by nil usage: %+v", s)
	}
	s.AddUsage(&llm.Usage{PromptTokens: 100, CompletionTokens: 50, CachedTokens: 20, CacheWriteTokens: 7})
	s.AddUsage(&llm.Usage{PromptTokens: 30, CompletionTokens: 10, CachedTokens: 5, CacheWriteTokens: 3})
	want := Session{TotalPromptTokens: 130, TotalCompletionTokens: 60, TotalCachedTokens: 25, TotalCacheWriteTokens: 10}
	if s != want {
		t.Errorf("Session = %+v, want %+v", s, want)
	}
}
