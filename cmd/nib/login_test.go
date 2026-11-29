package main

import (
	"errors"
	"strings"
	"testing"
)

// TestSubcommands_Refuse: nib login and nib mcp turn away a missing,
// extra or unknown argument as a setup error, before anything starts.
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
