package toolperm

import (
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
)

// Rule is one parsed grant: tool and argument glob.
type Rule struct {
	// Tool is the tool name, e.g. "Bash" or "Read".
	Tool string
	// Arg is the argument glob; "" matches any.
	Arg string
}

// shellTools are the tool names that denote shell/script execution.
var shellTools = map[string]bool{
	"bash": true, "sh": true, "shell": true, "exec": true,
}

// IsShell reports whether the rule grants shell/script execution.
func (r Rule) IsShell() bool { return shellTools[strings.ToLower(r.Tool)] }

// String renders the rule in its canonical grant form.
func (r Rule) String() string {
	if r.Arg == "" {
		return r.Tool
	}
	return r.Tool + "(" + r.Arg + ")"
}

// Strings renders a rule set to canonical grant strings.
func Strings(rules []Rule) []string {
	if len(rules) == 0 {
		return nil
	}
	out := make([]string, len(rules))
	for i, r := range rules {
		out[i] = r.String()
	}
	return out
}

// AnyShell reports whether any rule grants shell execution.
func AnyShell(rules []Rule) bool {
	for _, r := range rules {
		if r.IsShell() {
			return true
		}
	}
	return false
}

// ParseRule parses one grant token such as "Bash(git *)".
func ParseRule(s string) (Rule, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return Rule{}, fmt.Errorf("toolperm: empty rule")
	}
	open := strings.IndexByte(s, '(')
	if open < 0 {
		return Rule{Tool: s}, nil
	}
	if !strings.HasSuffix(s, ")") {
		return Rule{}, fmt.Errorf("toolperm: rule %q has '(' without closing ')'", s)
	}
	tool := strings.TrimSpace(s[:open])
	arg := strings.TrimSpace(s[open+1 : len(s)-1])
	if tool == "" {
		return Rule{}, fmt.Errorf("toolperm: rule %q has no tool name", s)
	}
	if arg == "" {
		// "Bash()" is rejected; a bare name grants any argument.
		return Rule{}, fmt.Errorf("toolperm: rule %q has empty parentheses (use bare %q for any argument)", s, tool)
	}
	return Rule{Tool: tool, Arg: arg}, nil
}

// ParseField parses a frontmatter allowed-tools or disallowed-tools value.
func ParseField(v any) ([]Rule, error) {
	var tokens []string
	switch t := v.(type) {
	case nil:
		return nil, nil
	case string:
		tokens = splitRules(t)
	case []string:
		for _, e := range t {
			tokens = append(tokens, splitRules(e)...)
		}
	case []any:
		for _, e := range t {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("toolperm: list element %v is not a string", e)
			}
			tokens = append(tokens, splitRules(s)...)
		}
	default:
		return nil, fmt.Errorf("toolperm: unsupported allowed-tools type %T", v)
	}

	var rules []Rule
	var errs []error
	for _, tok := range tokens {
		r, err := ParseRule(tok)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		rules = append(rules, r)
	}
	if len(errs) > 0 {
		return rules, joinErrs(errs)
	}
	return rules, nil
}

// splitRules splits on whitespace and commas outside parentheses.
func splitRules(s string) []string {
	var tokens []string
	var b strings.Builder
	depth := 0
	flush := func() {
		if b.Len() > 0 {
			tokens = append(tokens, b.String())
			b.Reset()
		}
	}
	for _, r := range s {
		switch {
		case r == '(':
			depth++
			b.WriteRune(r)
		case r == ')':
			if depth > 0 {
				depth--
			}
			b.WriteRune(r)
		case (r == ' ' || r == '\t' || r == '\n' || r == ',') && depth == 0:
			flush()
		default:
			b.WriteRune(r)
		}
	}
	flush()
	return tokens
}

// Matcher checks tool calls against allow and deny rules.
type Matcher struct {
	allow []compiledRule
	deny  []compiledRule
	// none is DenyAll's mark: every question is answered no.
	none bool
}

// compiledRule pairs a Rule with its compiled glob.
type compiledRule struct {
	Rule
	re *regexp.Regexp // nil when Arg is "" or the glob failed
}

// New builds a Matcher from allow and deny rules.
func New(allow, deny []Rule) *Matcher {
	return &Matcher{allow: compileRules(allow), deny: compileRules(deny)}
}

func compileRules(rules []Rule) []compiledRule {
	out := make([]compiledRule, 0, len(rules))
	for _, r := range rules {
		cr := compiledRule{Rule: r}
		if r.Arg != "" {
			re, err := globRegexp(r.Arg)
			if err != nil {
				slog.Warn("toolperm: glob failed to compile; rule never matches", "rule", r.String(), "err", err)
			}
			cr.re = re
		}
		out = append(out, cr)
	}
	return out
}

// DenyAll returns a matcher refusing every tool and call.
func DenyAll() *Matcher { return &Matcher{none: true} }

// hasAllowList reports whether any allow rules are present.
func (m *Matcher) hasAllowList() bool { return len(m.allow) > 0 }

// grantsTool reports whether an allow rule names the tool.
func (m *Matcher) grantsTool(tool string) bool {
	for _, r := range m.allow {
		if strings.EqualFold(r.Tool, tool) {
			return true
		}
	}
	return false
}

// Admits reports whether a tool is offered at all.
func (m *Matcher) Admits(tool string) bool {
	return !m.none && !m.deniesTool(tool) && (!m.hasAllowList() || m.grantsTool(tool))
}

// deniesTool reports whether a bare deny names the tool.
func (m *Matcher) deniesTool(tool string) bool {
	for _, r := range m.deny {
		if r.Arg == "" && strings.EqualFold(r.Tool, tool) {
			return true
		}
	}
	return false
}

// Allows reports whether the tool may run with arg.
func (m *Matcher) Allows(tool, arg string) bool {
	for _, r := range m.deny {
		if r.matches(tool, arg) {
			return false
		}
	}
	for _, r := range m.allow {
		if r.matches(tool, arg) {
			return true
		}
	}
	return false
}

// PermitsArg reports whether a granted tool may run arg.
func (m *Matcher) PermitsArg(tool, arg string) bool {
	if m.none {
		return false
	}
	for _, r := range m.deny {
		if r.matches(tool, arg) {
			return false
		}
	}
	if !m.grantsTool(tool) {
		// A tool the allow set never names is permitted.
		return true
	}
	for _, r := range m.allow {
		if r.matches(tool, arg) {
			return true
		}
	}
	return false
}

// HasArgRules reports whether any rule limits tool by argument.
func (m *Matcher) HasArgRules(tool string) bool {
	for _, set := range [][]compiledRule{m.allow, m.deny} {
		for _, r := range set {
			if r.Arg != "" && strings.EqualFold(r.Tool, tool) {
				return true
			}
		}
	}
	return false
}

// HasShellControl reports whether cmd holds a shell control operator.
func HasShellControl(cmd string) bool {
	return strings.ContainsAny(cmd, ";|&\n`") || strings.Contains(cmd, "$(")
}

// matches reports whether the rule covers tool and arg.
func (r compiledRule) matches(tool, arg string) bool {
	if !strings.EqualFold(r.Tool, tool) {
		return false
	}
	if r.Arg == "" {
		return true
	}
	return r.re != nil && r.re.MatchString(arg)
}

// HasWildcard reports whether s holds an argument-glob wildcard.
func HasWildcard(s string) bool { return strings.ContainsAny(s, "*?") }

// globRegexp compiles a glob into an anchored regexp.
func globRegexp(pattern string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString(`\A`)
	for _, r := range pattern {
		switch r {
		case '*':
			b.WriteString(`.*`)
		case '?':
			b.WriteString(`.`)
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString(`\z`)
	return regexp.Compile(b.String())
}

// joinErrs joins rule-parse errors under an invalid-rule count.
func joinErrs(errs []error) error {
	return fmt.Errorf("toolperm: %d invalid rule(s): %w", len(errs), errors.Join(errs...))
}
