package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"github.com/latebit-io/nib/ai/llmconfig"
	"github.com/latebit-io/nib/kit/nib"
)

// loginUsage is `nib login`'s help line.
const loginUsage = "usage: nib login [--root <path>] [<profile>]   sign in to a model profile, or save its API key; without a profile, list them"

// runLogin is `nib login`: it stores a sign-in or key.
func runLogin(args []string) error {
	root, rest, err := parseRooted("login", loginUsage, args)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return listProfiles(root)
	}
	if len(rest) != 1 {
		return setupErr("%s", loginUsage)
	}
	profile := rest[0]
	resolved, err := nib.UseProfile(root, profile)
	if err != nil {
		return setupErr("%v", trustHint(root, err))
	}
	// Each signal ends the prompt and restores echo.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()
	// The refusals come before any key or sign-in.
	if reserved(profile) {
		return setupErr("%q is not a name a profile can be set up under: rename the profile", profile)
	}
	if err := resolved.Validate(); err != nil {
		return setupErr("%v", err)
	}
	if resolved.OAuthProvider == "" {
		// The key is saved for the address asked for.
		endpoint, err := nib.KeyEndpoint(root, profile)
		if err != nil {
			return setupErr("%v", err)
		}
		key, err := readKey(ctx, root, profile, endpoint, os.Stdin)
		if err == nil {
			err = nib.SaveKeyAt(root, profile, endpoint, key)
		}
		if err != nil {
			return setupErr("API key for %s: %v", profile, err)
		}
		fmt.Printf("Saved the API key for %s at %s.\n", profile, endpoint)
		if base := os.Getenv("LLM_BASE_URL"); base != "" && strings.TrimRight(base, "/") != endpoint {
			fmt.Printf("While LLM_BASE_URL points elsewhere (%s), sessions do not use this key.\n", base)
		}
	} else {
		err = nib.Login(ctx, root, profile, nib.LoginOptions{
			Notify: func(msg string) { fmt.Fprintln(os.Stderr, msg) },
		})
		if err != nil {
			return setupErr("sign-in to %s: %v", profile, err)
		}
		fmt.Printf("Signed in to %s. Sessions use this sign-in and refresh it.\n", profile)
	}
	return activate(root, resolved)
}

// listProfiles prints the profiles and how to set each up.
func listProfiles(root string) error {
	states := nib.Profiles(root)
	current := ""
	for _, p := range states {
		if p.Active {
			current = p.Name
		}
	}
	fmt.Println(profileTable(root, states, current, false) + missingChoice(root))
	if cfg, _ := llmconfig.Resolve(root); cfg.Untrusted() != nil {
		fmt.Println(warningLine(cfg.Untrusted(), root))
	}
	// With no profile starred, the start-up model is printed.
	r, err := nib.ResolveProvider(root)
	if err == nil && current == "" && r.HasProvider() {
		fmt.Printf("Sessions start with %s %s.\n", r.Model, where(r))
	}
	fmt.Println(loginUsage)
	return nil
}

// activate makes chosen the start-up profile when none works.
func activate(root string, chosen *llmconfig.Resolved) error {
	profile := chosen.Profile
	current, _, err := newProvider(root)
	switch {
	case err == nil && current.Profile == profile:
		fmt.Printf("Sessions start with %s.\n", profile)
	case err == nil:
		fmt.Printf("Sessions still start %s; switch in a session with /model %s.\n", where(current), arg(profile))
	// No profile worked: the one set up takes over.
	default:
		if !errors.Is(err, errNoCredentials) {
			fmt.Printf("Sessions here did not start: %v\n", err)
		}
		fmt.Println(strings.TrimSpace(profile + " is ready. " + saveChoice(root, chosen, "")))
	}
	return nil
}

// readKey reads an API key from in, hidden at terminals.
func readKey(ctx context.Context, root, profile, endpoint string, in *os.File) (string, error) {
	info, err := in.Stat()
	if err != nil {
		return "", err
	}
	echo := func(on string) error {
		cmd := exec.Command("stty", on)
		cmd.Stdin = in
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("stty %s: %w: %s", on, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	// A device is read only once its echo is off.
	if info.Mode()&os.ModeCharDevice != 0 {
		pipe := fmt.Sprintf("pipe it in, as in %s < key.txt", loginHint(root, profile))
		if _, err := exec.LookPath("stty"); err != nil {
			return "", fmt.Errorf("the key cannot be hidden here (%w): %s", err, pipe)
		}
		if err := echo("-echo"); err != nil {
			return "", fmt.Errorf("the key cannot be hidden here (%w): %s", err, pipe)
		}
		fmt.Fprintf(os.Stderr, "API key for %s at %s (not shown): ", profile, endpoint)
		defer func() {
			fmt.Fprintln(os.Stderr)
			if err := echo("echo"); err != nil {
				fmt.Fprintf(os.Stderr, "nib: the terminal's echo was not restored (%v): run stty echo\n", err)
			}
		}()
	}
	type line struct {
		text string
		err  error
	}
	read := make(chan line, 1)
	go func() {
		text, err := bufio.NewReader(in).ReadString('\n')
		read <- line{text, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case l := <-read:
		key := strings.TrimSpace(l.text)
		switch {
		case l.err != nil && !errors.Is(l.err, io.EOF):
			return "", l.err
		case key == "":
			return "", errors.New("no key was given")
		}
		return key, nil
	}
}
