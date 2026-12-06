// Package dyncontext expands dynamic-context directives in skill/command bodies.
package dyncontext

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/latebit-io/nib/kit/toolperm"
)

// gateTool is the tool name directives are matched against.
const gateTool = "Bash"

// Runner runs a shell command, returning its combined output.
type Runner interface {
	Run(ctx context.Context, command string) (output string, err error)
}

var (
	// fencedExecRe matches a ```! block and captures its command.
	fencedExecRe = regexp.MustCompile("(?s)```!\\s*\n(.*?)\n```")
	// inlineRe matches an inline !`cmd` directive.
	inlineRe = regexp.MustCompile("!`([^`]+)`")
	// inlinePassRe matches a code fence or an inline directive.
	inlinePassRe = regexp.MustCompile("(?s)(```.*?```)|!`([^`]+)`")
)

// Expand replaces body's directives with their gated output.
func Expand(ctx context.Context, body string, perm *toolperm.Matcher, runner Runner) string {
	if perm == nil {
		perm = toolperm.DenyAll()
	}
	body = fencedExecRe.ReplaceAllStringFunc(body, func(match string) string {
		cmd := strings.TrimSpace(fencedExecRe.FindStringSubmatch(match)[1])
		return renderDirective(ctx, cmd, perm, runner)
	})
	body = inlinePassRe.ReplaceAllStringFunc(body, func(match string) string {
		sm := inlinePassRe.FindStringSubmatch(match)
		if sm[1] != "" {
			return match // a normal code fence — leave its contents verbatim
		}
		return renderDirective(ctx, strings.TrimSpace(sm[2]), perm, runner)
	})
	return body
}

// HasDirectives reports whether body contains any dynamic-context directive.
func HasDirectives(body string) bool {
	return inlineRe.MatchString(body) || fencedExecRe.MatchString(body)
}

// renderDirective gates one command and returns the text to inline.
func renderDirective(ctx context.Context, cmd string, perm *toolperm.Matcher, runner Runner) string {
	if cmd == "" {
		return ""
	}
	if !perm.Allows(gateTool, cmd) {
		return fmt.Sprintf("[blocked: command %q is not permitted by this skill's tool grants]", cmd)
	}
	// A command containing a shell control operator is blocked.
	if op, bad := shellControl(cmd); bad {
		return fmt.Sprintf("[blocked: command %q contains shell operator %q, not permitted in dynamic context]", cmd, op)
	}
	if runner == nil {
		return fmt.Sprintf("[unavailable: no command runner for %q]", cmd)
	}
	out, err := runner.Run(ctx, cmd)
	if err != nil {
		return fmt.Sprintf("[error running %q: %v]\n%s", cmd, err, strings.TrimRight(out, "\n"))
	}
	return strings.TrimRight(out, "\n")
}

// shellControl returns a shell control operator found in cmd.
func shellControl(cmd string) (string, bool) {
	if i := strings.Index(cmd, "$("); i >= 0 {
		return "$(", true
	}
	const operators = ";|&`<>()\n"
	if i := strings.IndexAny(cmd, operators); i >= 0 {
		return string(cmd[i]), true
	}
	return "", false
}
