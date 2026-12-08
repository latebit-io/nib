package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/latebit-io/nib/ai/llmconfig"
)

// llmUsage is the usage of nib llm.
const llmUsage = `usage: nib llm trust [--root <path>]   use the addresses, keys and sign-ins this project's .project/llm.json sets`

// runLLM runs nib llm's verbs.
func runLLM(args []string) error {
	if len(args) == 0 {
		return setupErr("%s", llmUsage)
	}
	verb := args[0]
	root, rest, err := parseRooted("llm "+verb, llmUsage, args[1:])
	if err != nil {
		return err
	}
	if verb == "trust" && len(rest) == 0 {
		info, err := os.Stdin.Stat()
		if err != nil {
			return setupErr("%v", err)
		}
		return trustLLM(root, os.Stdin, os.Stdout, info.Mode()&os.ModeCharDevice != 0)
	}
	return setupErr("%s", llmUsage)
}

// trustLLM shows root's llm.json, recording it on a yes.
func trustLLM(root string, in io.Reader, out io.Writer, terminal bool) error {
	_, err := llmconfig.TrustProject(root, func(cfg *llmconfig.Config) error {
		var b strings.Builder
		fmt.Fprintf(&b, ".project/llm.json in %s sets:\n", strconv.Quote(root))
		set := 0
		for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
			if route := routing(cfg.Profiles[name]); route != "" {
				fmt.Fprintf(&b, "  %s: %s\n", strconv.Quote(name), route)
				set++
			}
		}
		if set == 0 {
			b.WriteString("  no address, key or sign-in\n")
		}
		if terminal {
			b.WriteString("Trust this file? [y/N] ")
		}
		// An answer counts only after the whole file was shown.
		if _, err := io.WriteString(out, b.String()); err != nil {
			return fmt.Errorf("not trusted: show the file: %w", err)
		}
		if !terminal {
			return errors.New("not trusted: nib llm trust asks for a yes at a terminal")
		}
		answer, err := bufio.NewReader(in).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if a := strings.ToLower(strings.TrimSpace(answer)); a != "y" && a != "yes" {
			return errors.New("not trusted")
		}
		return nil
	})
	if err != nil {
		return setupErr("%v", err)
	}
	if _, err := fmt.Fprintf(out, "Trusted .project/llm.json in %s. A changed file must be trusted again.\n", strconv.Quote(root)); err != nil {
		return setupErr("trusted, but: %v", err)
	}
	return nil
}

// routing lists p's address, key and sign-in settings, quoted.
func routing(p llmconfig.Profile) string {
	var set []string
	for _, f := range []struct{ label, value string }{
		{"address ", p.BaseURL}, {"key from ", p.APIKeyEnv}, {"sign-in ", p.OAuthProvider}, {"api ", p.API},
	} {
		if f.value != "" {
			set = append(set, f.label+strconv.Quote(f.value))
		}
	}
	return strings.Join(set, ", ")
}

// trustHint names the trust command after an untrusted-file error.
func trustHint(root string, err error) error {
	if !errors.Is(err, llmconfig.ErrUntrusted) {
		return err
	}
	return fmt.Errorf("%w; run %s to use them", err, llmTrustCommand(root))
}

// llmTrustCommand is the command that trusts root's llm.json.
func llmTrustCommand(root string) string {
	return strings.TrimSpace("nib llm trust " + rootArg(root))
}

// heldStart is the refusal to start root's sessions on profile.
func heldStart(root, profile string) error {
	cfg, _ := llmconfig.Resolve(root)
	if err := cfg.Diverted(profile); err != nil {
		return trustHint(root, err)
	}
	return nil
}
