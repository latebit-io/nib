package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// kept lists the servers of cfg with the list each is kept in.
func kept(servers []Server) string {
	var out []string
	for _, s := range servers {
		out = append(out, s.Name+"/"+string(s.Scope))
	}
	return strings.Join(out, " ")
}

// TestLists: a server kept in each list is found by a session of that
// project, the local one only there, and what else a file holds stays.
func TestLists(t *testing.T) {
	project, other := t.TempDir(), t.TempDir()
	file := filepath.Join(t.TempDir(), "nib", UserConfigName)
	lists := Lists{UserFile: file, ProjectDir: project}
	// A file left readable by others, holding null, is taken over as empty.
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("null"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, ProjectConfigName), []byte(`{"note": 12345678901234567890, "mcpServers": {"old": {"command": "old"}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for scope, s := range map[Scope]Server{
		ScopeLocal:   {Name: "mine", Command: "/bin/mine", Args: []string{"serve", "--x"}, Env: map[string]string{"A": "b"}},
		ScopeUser:    {Name: "web", URL: "https://example.com/mcp", Headers: map[string]string{"X-Key": "k"}, ClientID: "id"},
		ScopeProject: {Name: "shared", Command: "shared"},
	} {
		if _, err := lists.Add(scope, s); err != nil {
			t.Fatalf("Add(%s): %v", scope, err)
		}
	}
	if info, err := os.Stat(file); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the person's file: %v, %v; want it private", info, err)
	}
	if data, err := os.ReadFile(filepath.Join(project, ProjectConfigName)); err != nil || !strings.Contains(string(data), `"note": 12345678901234567890`) {
		t.Errorf("the project's file lost what it held: %s, %v", data, err)
	}

	cfg, err := Discover(DiscoverOptions{ProjectDir: project, UserFile: file, TrustProject: true})
	if err != nil || kept(cfg.Servers) != "mine/local old/project shared/project web/user" {
		t.Fatalf("servers here = %q, %v", kept(cfg.Servers), err)
	}
	for _, s := range cfg.Servers {
		switch s.Name {
		case "mine":
			if s.Target() != "/bin/mine serve --x" || s.Env["A"] != "b" || s.Origin != OriginUser {
				t.Errorf("mine = %+v", s)
			}
		case "web":
			if s.URL != "https://example.com/mcp" || s.Headers["X-Key"] != "k" || s.ClientID != "id" {
				t.Errorf("web = %+v", s)
			}
		}
	}
	elsewhere, err := Discover(DiscoverOptions{ProjectDir: other, UserFile: file})
	if err != nil || kept(elsewhere.Servers) != "web/user" {
		t.Errorf("servers in another project = %q, %v; want the user's only", kept(elsewhere.Servers), err)
	}
}

// TestLists_Refusals: a taken name, a bad name and a server a session
// would refuse are not written.
func TestLists_Refusals(t *testing.T) {
	file := filepath.Join(t.TempDir(), UserConfigName)
	lists := Lists{UserFile: file, ProjectDir: t.TempDir()}
	if _, err := lists.Add(ScopeUser, Server{Name: "one", Command: "one"}); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		scope Scope
		s     Server
	}{
		"a name the list has":    {ScopeUser, Server{Name: "one", Command: "two"}},
		"a name with a space":    {ScopeUser, Server{Name: "two servers", Command: "two"}},
		"no command":             {ScopeUser, Server{Name: "two"}},
		"a loader variable":      {ScopeUser, Server{Name: "two", Command: "two", Env: map[string]string{"LD_PRELOAD": "x"}}},
		"a secret in a project":  {ScopeProject, Server{Name: "two", URL: "https://example.com", Headers: map[string]string{"A": "${HOME}"}}},
		"a scope nobody has":     {Scope("team"), Server{Name: "two", Command: "two"}},
		"a url that is not http": {ScopeUser, Server{Name: "two", URL: "file:///etc/passwd"}},
		"a file grown too large": {ScopeUser, Server{Name: "two", Command: "two", Args: []string{strings.Repeat("x", maxConfigBytes)}}},
	} {
		if _, err := lists.Add(tc.scope, tc.s); err == nil {
			t.Errorf("%s: Add succeeded", name)
		}
	}
	cfg, err := Discover(DiscoverOptions{UserFile: file})
	if err != nil || kept(cfg.Servers) != "one/user" {
		t.Errorf("servers after the refusals = %q, %v", kept(cfg.Servers), err)
	}
}

// TestLists_Remove: without a scope the one list that has the name
// loses it; a name in two lists must be told apart.
func TestLists_Remove(t *testing.T) {
	file := filepath.Join(t.TempDir(), UserConfigName)
	lists := Lists{UserFile: file, ProjectDir: t.TempDir()}
	for _, scope := range []Scope{ScopeLocal, ScopeUser} {
		if _, err := lists.Add(scope, Server{Name: "twice", Command: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := lists.Add(ScopeProject, Server{Name: "once", Command: "x"}); err != nil {
		t.Fatal(err)
	}
	if scope, err := lists.Remove("", "once"); err != nil || scope != ScopeProject {
		t.Errorf("Remove(once) = %q, %v; want it out of the project list", scope, err)
	}
	if _, err := lists.Remove("", "twice"); err == nil || !strings.Contains(err.Error(), "local and user") {
		t.Errorf("Remove(twice) = %v; want it to ask which list", err)
	}
	if _, err := lists.Remove(ScopeUser, "twice"); err != nil {
		t.Errorf("Remove(user, twice): %v", err)
	}
	if _, err := lists.Remove("", "nothing"); err == nil {
		t.Error("Remove(nothing) succeeded")
	}
	cfg, err := Discover(DiscoverOptions{ProjectDir: lists.ProjectDir, UserFile: file, TrustProject: true})
	if err != nil || kept(cfg.Servers) != "twice/local" {
		t.Errorf("servers left = %q, %v; want the local one", kept(cfg.Servers), err)
	}
}
