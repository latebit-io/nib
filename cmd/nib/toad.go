package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/extension"
	"github.com/latebit-io/nib/kit/extension/code"
)

// toadProgram is Toad's command name.
const toadProgram = "toad"

// toadDefaults are the extensions on by default in Toad.
var toadDefaults = extension.Switches{Enable: []string{code.Name}}

// replaceProcess is syscall.Exec; tests replace it.
var replaceProcess = syscall.Exec

// runToad replaces nib with Toad running `nib acp` in root.
func runToad(c config, root string) error {
	toad, err := exec.LookPath(toadProgram)
	if err != nil {
		return setupErr("--toad needs Toad: uv tool install batrachian-toad")
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find nib's own path: %w", err)
	}
	// nib acp reads the budget from the environment.
	if c.budget != 0 {
		if err := os.Setenv(envTaskTokenBudget, strconv.Itoa(c.budget)); err != nil {
			return fmt.Errorf("pass the budget on: %w", err)
		}
	}
	switches := toadSwitches(configuredSwitches(), c.switches())
	// An unknown extension is refused before Toad starts.
	registry, err := extensions()
	if err == nil {
		_, err = registry.Select(switches)
	}
	if err != nil {
		return setupErr("%v", err)
	}
	command := agentCommand(c, self, switches)
	argv := []string{toadProgram, "acp", command, "--title", brand.Name, root}
	if err := replaceProcess(toad, argv, os.Environ()); err != nil {
		return fmt.Errorf("start Toad: %w", err)
	}
	return nil
}

// toadSwitches layers saved settings, then flags, over Toad's defaults.
func toadSwitches(saved, flags extension.Switches) extension.Switches {
	return toadDefaults.Then(saved).Then(flags)
}

// agentCommand is the shell command Toad starts nib with.
func agentCommand(c config, self string, switches extension.Switches) string {
	parts := []string{shellQuote(self), "acp"}
	if c.approve {
		parts = append(parts, "--approve")
	}
	if len(switches.Enable) > 0 {
		parts = append(parts, "--with", shellQuote(strings.Join(switches.Enable, ",")))
	}
	if len(switches.Disable) > 0 {
		parts = append(parts, "--without", shellQuote(strings.Join(switches.Disable, ",")))
	}
	if c.debug {
		parts = append(parts, "--debug")
	}
	return strings.Join(parts, " ")
}
