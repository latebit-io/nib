package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/latebit-io/nib/kit/nib"
)

// loginUsage is `nib login`'s help line.
const loginUsage = "usage: nib login [--root <path>] <profile>   sign in to a model profile's provider (chatgpt, copilot)"

// runLogin is `nib login`: it signs the person in to the named model
// profile's provider and keeps the sign-in, which later sessions use
// and refresh.
func runLogin(args []string) error {
	root, rest, err := parseRooted("login", loginUsage, args)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return setupErr("%s", loginUsage)
	}
	profile := rest[0]
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	err = nib.Login(ctx, root, profile, nib.LoginOptions{
		Notify: func(msg string) { fmt.Fprintln(os.Stderr, msg) },
	})
	if err != nil {
		return setupErr("sign-in to %s: %v", profile, err)
	}
	fmt.Printf("Signed in to %s. Sessions use this sign-in and refresh it.\n", profile)
	return nil
}
