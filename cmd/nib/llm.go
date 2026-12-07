package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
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
		return trustLLM(root)
	}
	return setupErr("%s", llmUsage)
}

// trustLLM approves root's llm.json and prints what it routes.
func trustLLM(root string) error {
	cfg, err := llmconfig.TrustProject(root)
	if err != nil {
		return setupErr("%v", err)
	}
	fmt.Printf("Trusted .project/llm.json in %s. A changed file must be trusted again.\n", root)
	for _, name := range slices.Sorted(maps.Keys(cfg.Profiles)) {
		if set := routing(cfg.Profiles[name]); set != "" {
			fmt.Printf("  %s: %s\n", name, set)
		}
	}
	return nil
}

// routing lists p's address, key and sign-in settings.
func routing(p llmconfig.Profile) string {
	var set []string
	for _, f := range []struct{ label, value string }{
		{"address ", p.BaseURL}, {"key from ", p.APIKeyEnv}, {"sign-in ", p.OAuthProvider}, {"api ", p.API},
	} {
		if f.value != "" {
			set = append(set, f.label+f.value)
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
