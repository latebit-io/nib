package bash

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFileWriteGuard(t *testing.T) {
	tests := []struct {
		name    string
		command string
		blocked bool // true if guard should return non-empty error
	}{
		// --- Allowed commands ---
		{name: "simple build", command: "go build ./...", blocked: false},
		{name: "run tests", command: "go test ./...", blocked: false},
		{name: "gofmt check", command: "gofmt -l .", blocked: false},
		{name: "pipe", command: "go test ./... | head -20", blocked: false},
		{name: "echo no redirect", command: "echo hello", blocked: false},
		{name: "stderr to stdout", command: "go build ./... 2>&1", blocked: false},
		{name: "stdout to devnull", command: "go build ./... > /dev/null", blocked: false},
		{name: "stderr to devnull", command: "go test ./... 2>/dev/null", blocked: false},
		{name: "both to devnull", command: "cmd > /dev/null 2>&1", blocked: false},
		{name: "redirect to dev stdout", command: "echo test > /dev/stdout", blocked: false},
		{name: "redirect to dev stderr", command: "echo test > /dev/stderr", blocked: false},
		{name: "redirect to tmp", command: "go test -v ./... > /tmp/test-output.log", blocked: false},
		{name: "redirect to quoted tmp", command: `go test -v ./... > "/tmp/test-output.log"`, blocked: false},
		{name: "redirect to TMPDIR", command: "go test -v > $TMPDIR/out.log", blocked: true},
		{name: "tee to devnull", command: "go test ./... | tee /dev/null", blocked: false},
		{name: "tee to tmp", command: "go test ./... | tee /tmp/out.log", blocked: false},
		{name: "process substitution", command: "diff <(cmd1) <(cmd2)", blocked: false},
		{name: "output process substitution", command: "cmd > >(tee /dev/null)", blocked: false},
		{name: "git diff", command: "git diff HEAD~1", blocked: false},
		{name: "make target", command: "make build", blocked: false},
		{name: "fd redirect devfd", command: "cmd > /dev/fd/1", blocked: false},

		// --- Blocked commands ---
		{name: "redirect to file", command: "echo hello > file.txt", blocked: true},
		{name: "append to file", command: "echo hello >> file.txt", blocked: true},
		{name: "head to file", command: "head -n -1 tui_view.go > /tmp_view.go", blocked: true},
		{name: "cat heredoc to file", command: "cat << EOF > main.go", blocked: true},
		{name: "redirect to go file", command: "gofmt -w . > output.go", blocked: true},
		{name: "sed in-place", command: "sed -i 's/old/new/' file.go", blocked: true},
		{name: "sed in-place backup", command: "sed -i.bak 's/old/new/' file.go", blocked: true},
		{name: "sed in-place backup no dot", command: "sed -ibak 's/old/new/' file.go", blocked: true},
		{name: "perl in-place", command: "perl -i -pe 's/old/new/' file.go", blocked: true},
		{name: "perl combined -pi", command: "perl -pi -e 's/old/new/' file.go", blocked: true},
		{name: "perl combined -ip", command: "perl -ip -e 's/old/new/' file.go", blocked: true},
		{name: "perl -0777pi", command: "perl -0777pi -e 's/old/new/' file.go", blocked: true},
		{name: "sed with flags then -i", command: "sed -E -i 's/old/new/' file.go", blocked: true},
		{name: "sed combined -ni", command: "sed -ni 's/old/new/p' file.go", blocked: true},
		{name: "sed --in-place", command: "sed --in-place 's/old/new/' file.go", blocked: true},
		{name: "tee to project file", command: "echo test | tee output.log", blocked: true},
		{name: "tee append to file", command: "echo test | tee -a build.log", blocked: true},
		{name: "redirect to relative path", command: "ls > listing.txt", blocked: true},
		{name: "redirect to subdir", command: "echo test > src/file.go", blocked: true},
		{name: "clobber redirect", command: "echo test >| file.txt", blocked: true},
		{name: "clobber no space", command: "echo test >|file.txt", blocked: true},

		// --- Heuristic catches these despite indirect intent ---
		{name: "sed with command sub containing -i", command: "sed $(echo -i) 's/x/y/' file.go", blocked: true},
		{name: "redirect to variable", command: "f=file.go; echo x > $f", blocked: true},

		// Known bypasses that need a full shell parser.
		{name: "bypass: tee safe then unsafe", command: "cmd | tee /dev/null file2.go", blocked: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := fileWriteGuard(tt.command)
			if tt.blocked && result == "" {
				t.Errorf("expected command to be blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected command to be allowed, got: %s\ncommand: %s", result, tt.command)
			}
		})
	}
}

func TestFileWriteGuardErrorMessage(t *testing.T) {
	// Verify the error message includes the target for debuggability.
	result := fileWriteGuard("echo hello > output.txt")
	if result == "" {
		t.Fatal("expected non-empty error")
	}
	// Should mention the file and the alternative tools.
	for _, want := range []string{"output.txt", "edit_file", "write_file"} {
		if !strings.Contains(result, want) {
			t.Errorf("error message missing %q: %s", want, result)
		}
	}
}

// TestSearchCommandGuard checks search commands are refused, naming a replacement.
func TestSearchCommandGuard(t *testing.T) {
	tests := []struct {
		name    string
		command string
		blocked bool
	}{
		// Allowed — non-search bash commands stay allowed.
		{"build", "go build ./...", false},
		{"echo no search tool", "echo grep is a word", false},
		{"go test", "go test ./agent/...", false},
		{"make build", "make build", false},

		// Blocked — direct invocations.
		{"grep", "grep -r TODO .", true},
		{"rg", "rg pattern", true},
		{"ripgrep", "ripgrep pattern", true},
		{"ag", "ag pattern .", true},
		{"ack", "ack TODO", true},
		{"find", "find . -name '*.go'", true},

		// Blocked: chained after separators.
		{"chained with &&", "cd src && grep TODO .", true},
		{"chained with ;", "cd src; grep TODO .", true},
		{"piped from another command", "cat *.go | grep TODO", true},

		// Blocked: newline-separated multi-line commands.
		{"newline-separated", "cd src\ngrep TODO .", true},
		{"newline at start of second tool", "echo hi\nfind . -name '*.go'", true},
		{"newline + spaces before tool", "set -e\n  rg pattern", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := searchCommandGuard(tt.command)
			if tt.blocked && result == "" {
				t.Errorf("expected blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected allowed but got: %s\ncommand: %s", result, tt.command)
			}
			if tt.blocked && !strings.Contains(result, "search_project") {
				t.Errorf("blocked-search error should name search_project: %s", result)
			}
		})
	}
}

// TestDestructiveCommandGuard checks which rm and git commands are blocked.
func TestDestructiveCommandGuard(t *testing.T) {
	tests := []struct {
		name    string
		command string
		blocked bool
	}{
		// Allowed.
		{"rm single file", "rm /tmp/scratch.log", false},
		{"rm with -f only", "rm -f /tmp/scratch.log", false},
		{"rm with --recursive alone (interactive)", "rm --recursive build/", false},
		{"git status", "git status", false},
		{"git diff", "git diff HEAD~1", false},
		{"git log", "git log --oneline -5", false},
		{"git fetch", "git fetch", false},

		// Blocked — recursive force delete in any flag order.
		{"rm -rf", "rm -rf build/", true},
		{"rm -fr", "rm -fr build/", true},
		{"rm with -rf among other flags", "rm -vrf build/", true},
		{"rm long flags", "rm --recursive --force build/", true},
		{"rm long flags reversed", "rm --force --recursive build/", true},

		// Blocked: recursive and force in separate short-flag tokens.
		{"rm split -r -f", "rm -r -f build/", true},
		{"rm split -f -r", "rm -f -r build/", true},
		{"rm split with extra flag between", "rm -r -v -f build/", true},
		{"rm split with prepended -v", "rm -v -r -f build/", true},
		// Allowed: a separator between the r and f flags.
		{"rm -r then separator then -f not cross-fired", "rm -r foo; cmd -f bar", false},

		// Blocked — git destructive ops.
		{"git push", "git push origin main", true},
		{"git push force", "git push --force origin main", true},
		{"git checkout file", "git checkout -- file.go", true},
		{"git checkout branch", "git checkout main", true},
		{"git switch", "git switch main", true},
		{"git reset hard", "git reset --hard HEAD~1", true},
		{"git clean -fd", "git clean -fd", true},
		{"git clean --force", "git clean --force", true},
		{"git clean --force -d", "git clean --force -d", true},
		{"git clean -f -d", "git clean -f -d", true},

		// Blocked: newline-separated destructive variants.
		{"rm long flags newline separated", "rm --recursive\n--force build/", true},
		{"rm split flags newline separated", "rm -r\n-f build/", true},
		{"git reset hard newline", "git reset\n--hard HEAD", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := destructiveCommandGuard(tt.command)
			if tt.blocked && result == "" {
				t.Errorf("expected blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected allowed but got: %s\ncommand: %s", result, tt.command)
			}
		})
	}
}

// TestRedactCommandPreview checks masking and rune-safe truncation.
func TestRedactCommandPreview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		in          string
		wantSuffix  string // expected suffix of the result; empty means no truncation
		wantPrefix  string // result must begin with this
		wantValid   bool   // result must be valid UTF-8
		shouldEqual string // when set, result must equal this exactly
	}{
		{
			name:        "short ASCII passes through trimmed",
			in:          "  go build ./...  ",
			shouldEqual: "go build ./...",
			wantValid:   true,
		},
		{
			name:       "long ASCII truncates with ellipsis",
			in:         strings.Repeat("a", 100),
			wantPrefix: strings.Repeat("a", 64),
			wantSuffix: "…",
			wantValid:  true,
		},
		{
			name: "multibyte glyph at cap boundary backs up to rune start",
			// Byte 64 lands inside a 3-byte CJK rune.
			in:         strings.Repeat("a", 63) + "世" + strings.Repeat("b", 30),
			wantPrefix: strings.Repeat("a", 63),
			wantSuffix: "…",
			wantValid:  true,
		},
		{
			name: "all multibyte content truncates cleanly",
			// The cut at 64 lands inside the 22nd rune.
			in:         strings.Repeat("世", 30),
			wantPrefix: strings.Repeat("世", 21), // 21 * 3 = 63 bytes <= 64
			wantSuffix: "…",
			wantValid:  true,
		},

		// Env-var masking: VALUE becomes <redacted>, the rest stays.
		{
			name:        "leading env assignment masked",
			in:          "OPENAI_API_KEY=sk-abc123 ./script.sh",
			shouldEqual: "OPENAI_API_KEY=<redacted> ./script.sh",
			wantValid:   true,
		},
		{
			name:        "multiple assignments all masked",
			in:          "FOO=bar BAZ=qux ./run",
			shouldEqual: "FOO=<redacted> BAZ=<redacted> ./run",
			wantValid:   true,
		},
		{
			name:        "non-secret env still over-redacted (acceptable)",
			in:          "PATH=/usr/bin echo hi",
			shouldEqual: "PATH=<redacted> echo hi",
			wantValid:   true,
		},
		{
			name:        "no equals sign — no masking",
			in:          "echo hello",
			shouldEqual: "echo hello",
			wantValid:   true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := redactCommandPreview(tt.in)
			if tt.shouldEqual != "" && got != tt.shouldEqual {
				t.Errorf("got %q, want %q", got, tt.shouldEqual)
			}
			if tt.wantPrefix != "" && !strings.HasPrefix(got, tt.wantPrefix) {
				t.Errorf("got %q, want prefix %q", got, tt.wantPrefix)
			}
			if tt.wantSuffix != "" && !strings.HasSuffix(got, tt.wantSuffix) {
				t.Errorf("got %q, want suffix %q", got, tt.wantSuffix)
			}
			if tt.wantValid && !utf8.ValidString(got) {
				t.Errorf("got %q is not valid UTF-8", got)
			}
		})
	}
}

// TestGuardCommand checks each guard's class, message and precedence.
func TestGuardCommand(t *testing.T) {
	tests := []struct {
		name         string
		command      string
		blocked      bool
		wantClass    GuardClass
		wantContains string
	}{
		// Single-guard rows — each command triggers exactly one guard.
		{"allowed build", "go build ./...", false, GuardNone, ""},
		{"file write blocked", "echo x > out.txt", true, GuardFileWrite, "write_file"},
		{"search blocked", "grep TODO .", true, GuardSearch, "search_project"},
		{"destructive blocked", "rm -rf build/", true, GuardDestructive, "destructive"},

		// Overlap rows: search wins over the approval-eligible classes.
		{"search precedence over file-write", "grep TODO . > out.txt", true, GuardSearch, "search_project"},
		{"search precedence over destructive", "grep TODO . && rm -rf build/", true, GuardSearch, "search_project"},
		// fileWriteGuard runs before destructiveCommandGuard.
		{"file-write precedence over destructive", "echo x > out.txt && rm -rf build/", true, GuardFileWrite, "write_file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			class, result := Classify(tt.command)
			if class != tt.wantClass {
				t.Errorf("Classify(%q) class = %v, want %v", tt.command, class, tt.wantClass)
			}
			if tt.blocked && result == "" {
				t.Errorf("expected blocked: %s", tt.command)
			}
			if !tt.blocked && result != "" {
				t.Errorf("expected allowed but got: %s\ncommand: %s", result, tt.command)
			}
			if tt.blocked && tt.wantContains != "" && !strings.Contains(result, tt.wantContains) {
				t.Errorf("expected error containing %q, got: %s", tt.wantContains, result)
			}
		})
	}
}
