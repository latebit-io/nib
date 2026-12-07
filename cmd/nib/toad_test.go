package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/brand"
	"github.com/latebit-io/nib/kit/extension"
)

// TestToadSwitches checks code is on unless switched off.
func TestToadSwitches(t *testing.T) {
	t.Parallel()
	on := func(names ...string) extension.Switches { return extension.Switches{Enable: names} }
	off := func(names ...string) extension.Switches { return extension.Switches{Disable: names} }
	cases := []struct {
		name         string
		saved, flags extension.Switches
		want         extension.Switches
	}{
		{"default", extension.Switches{}, extension.Switches{}, on("code")},
		{"flag adds", extension.Switches{}, on("patch"), on("code", "patch")},
		{"flag switches code off", extension.Switches{}, off("code"), off("code")},
		{"setting switches code off", off("code"), extension.Switches{}, off("code")},
		{"flag over setting", off("code"), on("code"), on("code")},
	}
	for _, tc := range cases {
		got := toadSwitches(tc.saved, tc.flags)
		if !slices.Equal(got.Enable, tc.want.Enable) || !slices.Equal(got.Disable, tc.want.Disable) {
			t.Errorf("%s: toadSwitches = %+v; want %+v", tc.name, got, tc.want)
		}
	}
}

// TestAgentCommand checks flags and switches reach `nib acp`, quoted.
func TestAgentCommand(t *testing.T) {
	t.Parallel()
	cases := []struct {
		cfg      config
		self     string
		switches extension.Switches
		want     string
	}{
		{config{}, "/bin/nib", extension.Switches{}, "/bin/nib acp"},
		{config{approve: true, debug: true}, "/bin/nib", extension.Switches{}, "/bin/nib acp --approve --debug"},
		{
			config{}, "/bin/nib", extension.Switches{Enable: []string{"code", "patch"}, Disable: []string{"todo"}},
			"/bin/nib acp --with code,patch --without todo",
		},
		{config{}, "/my apps/nib", extension.Switches{Enable: []string{"a b"}}, "'/my apps/nib' acp --with 'a b'"},
	}
	for _, tc := range cases {
		if got := agentCommand(tc.cfg, tc.self, tc.switches); got != tc.want {
			t.Errorf("agentCommand(%+v, %q, %+v) = %q; want %q", tc.cfg, tc.self, tc.switches, got, tc.want)
		}
	}
}

// TestRunToad checks Toad is started with nib as its agent.
func TestRunToad(t *testing.T) {
	bin := t.TempDir()
	toad := filepath.Join(bin, toadProgram)
	if err := os.WriteFile(toad, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv(brand.EnvConfigDir, t.TempDir())
	t.Setenv(envTaskTokenBudget, "")
	var path string
	var argv, env []string
	orig := replaceProcess
	t.Cleanup(func() { replaceProcess = orig })
	replaceProcess = func(p string, a, e []string) error {
		path, argv, env = p, a, e
		return nil
	}

	if err := runToad(config{approve: true, budget: 500, with: "patch"}, "/work/project"); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{toadProgram, "acp", shellQuote(self) + " acp --approve --with code,patch", "--title", "nib", "/work/project"}
	if path != toad || !slices.Equal(argv, want) {
		t.Errorf("started %q %q; want %q %q", path, argv, toad, want)
	}
	if !slices.Contains(env, envTaskTokenBudget+"=500") {
		t.Errorf("Toad's environment lacks %s=500", envTaskTokenBudget)
	}
}

// TestRunToad_Missing checks the error names how to install Toad.
func TestRunToad_Missing(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	err := runToad(config{}, ".")
	if _, ok := errors.AsType[setupError](err); !ok || !strings.Contains(err.Error(), "uv tool install batrachian-toad") {
		t.Errorf("runToad without Toad = %v; want a setup error naming the install command", err)
	}
}

// TestRunToad_UnknownExtension checks a mistyped extension stops the start.
func TestRunToad_UnknownExtension(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, toadProgram), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv(brand.EnvConfigDir, t.TempDir())
	orig := replaceProcess
	t.Cleanup(func() { replaceProcess = orig })
	started := false
	replaceProcess = func(string, []string, []string) error {
		started = true
		return nil
	}
	err := runToad(config{with: "nope"}, ".")
	if _, ok := errors.AsType[setupError](err); !ok || !strings.Contains(err.Error(), `unknown extension "nope"`) || started {
		t.Errorf("runToad with an unknown extension = %v, started %v; want it refused before Toad starts", err, started)
	}
}
