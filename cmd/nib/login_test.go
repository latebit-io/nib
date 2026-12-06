package main

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llmconfig"
)

// TestSubcommands_Refuse checks login and mcp reject bad arguments.
func TestSubcommands_Refuse(t *testing.T) {
	isolate(t)
	for _, tc := range []struct {
		run  func([]string) error
		args []string
		want string
	}{
		{runLogin, nil, "usage: nib login"},
		{runLogin, []string{"a", "b"}, "usage: nib login"},
		{runLogin, []string{"nope"}, `no model profile is named "nope"`},
		{runMCP, nil, "usage: nib mcp"},
		{runMCP, []string{"sideways"}, "usage: nib mcp"},
		{runMCP, []string{"trust", "extra"}, "usage: nib mcp"},
		{runMCP, []string{"login"}, "usage: nib mcp"},
		{runMCP, []string{"login", "nope"}, "no MCP server is named nope"},
	} {
		err := tc.run(tc.args)
		if _, setup := errors.AsType[setupError](err); !setup || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("args %q: err = %v, want a setup error saying %q", tc.args, err, tc.want)
		}
	}
}

// TestCredentialHint_Root checks the hinted sign-in names the project, shell-quoted.
func TestCredentialHint_Root(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	r := &llmconfig.Resolved{Profile: "chatgpt", OAuthProvider: "openai"}
	for root, want := range map[string]string{
		wd:             "run nib login chatgpt",
		"/srv/proj":    "run nib login --root /srv/proj chatgpt",
		"/srv/my proj": "run nib login --root '/srv/my proj' chatgpt",
		"/srv/it's":    `run nib login --root '/srv/it'\''s' chatgpt`,
	} {
		if got := credentialHint(r, root); got != want {
			t.Errorf("credentialHint(%q) = %q, want %q", root, got, want)
		}
	}
}
