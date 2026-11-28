package memory

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/latebit-io/nib/agent"
	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit"
	"github.com/latebit-io/nib/kit/contracttest"
	kitmemory "github.com/latebit-io/nib/kit/memory"
)

// mockStore implements [kitmemory.Store] for testing.
type mockStore struct {
	fetchDoc kitmemory.Document
	fetchErr error

	publishDoc kitmemory.Document
	publishErr error

	appendDoc kitmemory.Document
	appendErr error

	listPaths []string
	listErr   error

	// Track last calls for assertions.
	lastFetchPath   string
	lastPublishPath string
	lastPublishBody string
	lastPublishVer  int
	lastAppendPath  string
	lastAppendBody  string
	lastAppendVer   int
	lastListPath    string
}

func (m *mockStore) Fetch(_ context.Context, path string) (kitmemory.Document, error) {
	m.lastFetchPath = path
	return m.fetchDoc, m.fetchErr
}

func (m *mockStore) Publish(_ context.Context, path, body string, expectedVersion int) (kitmemory.Document, error) {
	m.lastPublishPath = path
	m.lastPublishBody = body
	m.lastPublishVer = expectedVersion
	return m.publishDoc, m.publishErr
}

func (m *mockStore) Append(_ context.Context, path, body string, expectedVersion int) (kitmemory.Document, error) {
	m.lastAppendPath = path
	m.lastAppendBody = body
	m.lastAppendVer = expectedVersion
	return m.appendDoc, m.appendErr
}

func (m *mockStore) List(_ context.Context, path string) ([]string, error) {
	m.lastListPath = path
	return m.listPaths, m.listErr
}

func assertContains(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("got %q, want substring %q", got, want)
	}
}

// assertResult checks the content substring and that IsError tracks the
// "Error:" convention: every refused/failed call must be flagged so the
// agent loop can distinguish it from a normal reply.
func assertResult(t *testing.T, r agent.ToolResult, want string) {
	t.Helper()
	assertContains(t, r.Content, want)
	if wantErr := strings.HasPrefix(want, "Error"); r.IsError != wantErr {
		t.Errorf("IsError = %v for %q, want %v", r.IsError, r.Content, wantErr)
	}
}

func toolCall(name, args string) llm.ToolCall {
	return llm.ToolCall{
		ID: "test-id",
		Function: llm.FunctionCall{
			Name:      name,
			Arguments: args,
		},
	}
}

var fetchToolTests = []struct {
	name       string
	args       string
	store      mockStore
	wantSubstr string
}{
	{"success", `{"path": "/index.md"}`, mockStore{fetchDoc: kitmemory.Document{Path: "/index.md", Body: "# Hello", Version: 3, Modified: "2026-04-01T00:00:00Z"}}, "version=3"},
	{"missing path", `{}`, mockStore{}, "Error: path is required"},
	{"invalid json", `{bad`, mockStore{}, "Error: invalid arguments"},
	{"not found", `{"path": "/nope.md"}`, mockStore{fetchErr: kitmemory.ErrNotFound}, "Error: memory: document not found"},
	{"relative path rejected", `{"path": "summary.md"}`, mockStore{}, "Error: path must be absolute"},
	{"section extraction", `{"path": "/doc.md", "section": "Current State"}`,
		mockStore{fetchDoc: kitmemory.Document{Path: "/doc.md", Version: 2, Modified: "2026-04-01T00:00:00Z", Body: "# Project\n\n## Current State\n\nBuilding memory.\n\n## Next Steps\n\nShip it.\n"}}, "Building memory."},
	{"section not found lists available", `{"path": "/doc.md", "section": "Nonexistent"}`,
		mockStore{fetchDoc: kitmemory.Document{Path: "/doc.md", Version: 1, Modified: "2026-04-01T00:00:00Z", Body: "# Project\n\n## Alpha\n\nContent.\n\n## Beta\n\nMore.\n"}}, "- Alpha"},
	{"section case insensitive", `{"path": "/doc.md", "section": "current state"}`,
		mockStore{fetchDoc: kitmemory.Document{Path: "/doc.md", Version: 1, Modified: "2026-04-01T00:00:00Z", Body: "## Current State\n\nFound it.\n"}}, "Found it."},
	{"large answers with sections", `{"path": "/big.md"}`,
		mockStore{fetchDoc: kitmemory.Document{Path: "/big.md", Version: 4, Body: largeDoc}}, "Call again with section"},
	{"large whole when asked", `{"path": "/big.md", "whole": true}`,
		mockStore{fetchDoc: kitmemory.Document{Path: "/big.md", Version: 4, Body: largeDoc}}, "tail line"},
}

// largeDoc is a document over the size memory_fetch returns unasked.
var largeDoc = "# Big\n\n## Part\n\n" + strings.Repeat("filler line\n", maxWholeBytes/12+1) + "tail line\n"

func TestFetchTool(t *testing.T) {
	for _, tt := range fetchToolTests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewFetchTool(&tt.store)
			result := tool.Execute(context.Background(), toolCall("memory_fetch", tt.args))
			assertResult(t, result, tt.wantSubstr)
		})
	}
}

func TestStoreInputs(t *testing.T) {
	t.Run("fetch passes path", func(t *testing.T) {
		s := &mockStore{fetchDoc: kitmemory.Document{Path: "/x.md", Version: 1}}
		tool := NewFetchTool(s)
		tool.Execute(context.Background(), toolCall("memory_fetch", `{"path": "/x.md"}`))
		if s.lastFetchPath != "/x.md" {
			t.Errorf("fetch path: got %q, want /x.md", s.lastFetchPath)
		}
	})

	t.Run("publish passes path, body, version", func(t *testing.T) {
		s := &mockStore{publishDoc: kitmemory.Document{Path: "/a.md", Version: 1}}
		tool := NewPublishTool(s)
		tool.Execute(context.Background(), toolCall("memory_publish",
			`{"path": "/a.md", "body": "content", "expected_version": 3}`))
		if s.lastPublishPath != "/a.md" {
			t.Errorf("path: got %q", s.lastPublishPath)
		}
		if s.lastPublishBody != "content" {
			t.Errorf("body: got %q", s.lastPublishBody)
		}
		if s.lastPublishVer != 3 {
			t.Errorf("version: got %d", s.lastPublishVer)
		}
	})

	t.Run("append passes path, body, version", func(t *testing.T) {
		s := &mockStore{appendDoc: kitmemory.Document{Path: "/j.md", Version: 2}}
		tool := NewAppendTool(s)
		tool.Execute(context.Background(), toolCall("memory_append",
			`{"path": "/j.md", "body": "entry", "expected_version": 1}`))
		if s.lastAppendPath != "/j.md" {
			t.Errorf("path: got %q", s.lastAppendPath)
		}
		if s.lastAppendBody != "entry" {
			t.Errorf("body: got %q", s.lastAppendBody)
		}
		if s.lastAppendVer != 1 {
			t.Errorf("version: got %d", s.lastAppendVer)
		}
	})

	t.Run("list passes path", func(t *testing.T) {
		s := &mockStore{listPaths: []string{"a.md"}}
		tool := NewListTool(s)
		tool.Execute(context.Background(), toolCall("memory_list", `{"path": "/docs/"}`))
		if s.lastListPath != "/docs/" {
			t.Errorf("path: got %q", s.lastListPath)
		}
	})
}

func TestPublishTool(t *testing.T) {
	tests := []struct {
		name       string
		args       string
		store      mockStore
		wantSubstr string
	}{
		{
			name: "create success",
			args: `{"path": "/arch.md", "body": "# Architecture", "expected_version": 0}`,
			store: mockStore{
				publishDoc: kitmemory.Document{Path: "/arch.md", Version: 1},
			},
			wantSubstr: "Published /arch.md (version=1)",
		},
		{
			name: "update success",
			args: `{"path": "/arch.md", "body": "# Updated", "expected_version": 2}`,
			store: mockStore{
				publishDoc: kitmemory.Document{Path: "/arch.md", Version: 3},
			},
			wantSubstr: "Published /arch.md (version=3)",
		},
		{
			name:       "missing path",
			args:       `{"body": "content", "expected_version": 0}`,
			wantSubstr: "Error: path is required",
		},
		{
			name:       "missing body",
			args:       `{"path": "/x.md", "expected_version": 0}`,
			wantSubstr: "Error: body is required",
		},
		{
			name:       "negative version rejected",
			args:       `{"path": "/x.md", "body": "content", "expected_version": -1}`,
			wantSubstr: "Error: expected_version must be >= 0",
		},
		{
			name:       "conflict error",
			args:       `{"path": "/x.md", "body": "content", "expected_version": 1}`,
			store:      mockStore{publishErr: kitmemory.ErrConflict},
			wantSubstr: "Error: memory: version conflict",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewPublishTool(&tt.store)
			result := tool.Execute(context.Background(), toolCall("memory_publish", tt.args))
			assertResult(t, result, tt.wantSubstr)
		})
	}
}

// TestPublishTool_Validator locks the contract that a configured
// [Validator] runs synchronously before the store is called and that
// a non-nil error blocks the write and surfaces the message verbatim.
func TestPublishTool_Validator(t *testing.T) {
	t.Run("nil validator allows all writes", func(t *testing.T) {
		s := &mockStore{publishDoc: kitmemory.Document{Path: "/x.md", Version: 1}}
		tool := NewPublishTool(s)
		result := tool.Execute(context.Background(), toolCall("memory_publish",
			`{"path": "/x.md", "body": "content", "expected_version": 0}`))
		assertContains(t, result.Content, "Published /x.md")
		if s.lastPublishPath != "/x.md" {
			t.Errorf("validator-less publish should still hit the store")
		}
	})

	t.Run("validator error blocks write and surfaces message", func(t *testing.T) {
		s := &mockStore{publishDoc: kitmemory.Document{Path: "/x.md", Version: 1}}
		v := func(_ /* path */ string, _ /* body */ string) error {
			return errors.New("schema violation: detail line")
		}
		tool := NewPublishTool(s, WithValidator(v))
		result := tool.Execute(context.Background(), toolCall("memory_publish",
			`{"path": "/x.md", "body": "content", "expected_version": 0}`))
		assertContains(t, result.Content, "schema violation: detail line")
		if !result.IsError {
			t.Errorf("validator rejection must set IsError")
		}
		if s.lastPublishPath != "" {
			t.Errorf("validator error must block store call; last publish path = %q", s.lastPublishPath)
		}
	})

	t.Run("validator nil error allows write", func(t *testing.T) {
		s := &mockStore{publishDoc: kitmemory.Document{Path: "/x.md", Version: 1}}
		v := func(string, string) error { return nil }
		tool := NewPublishTool(s, WithValidator(v))
		result := tool.Execute(context.Background(), toolCall("memory_publish",
			`{"path": "/x.md", "body": "content", "expected_version": 0}`))
		assertContains(t, result.Content, "Published /x.md")
	})

	t.Run("validator receives path and body", func(t *testing.T) {
		s := &mockStore{publishDoc: kitmemory.Document{Path: "/x.md", Version: 1}}
		var seenPath, seenBody string
		v := func(p, b string) error {
			seenPath = p
			seenBody = b
			return nil
		}
		tool := NewPublishTool(s, WithValidator(v))
		tool.Execute(context.Background(), toolCall("memory_publish",
			`{"path": "/x.md", "body": "content", "expected_version": 0}`))
		if seenPath != "/x.md" || seenBody != "content" {
			t.Errorf("validator received (%q, %q), want (/x.md, content)", seenPath, seenBody)
		}
	})
}

func TestAppendTool(t *testing.T) {
	tests := []struct {
		name       string
		args       string
		store      mockStore
		wantSubstr string
	}{
		{
			name: "success",
			args: `{"path": "/journal.md", "body": "## Entry", "expected_version": 2}`,
			store: mockStore{
				appendDoc: kitmemory.Document{Path: "/journal.md", Version: 3},
			},
			wantSubstr: "Appended to /journal.md (version=3)",
		},
		{
			name:       "version 0 rejected",
			args:       `{"path": "/j.md", "body": "text", "expected_version": 0}`,
			wantSubstr: "Error: expected_version must be >= 1",
		},
		{
			name:       "missing path",
			args:       `{"body": "text", "expected_version": 1}`,
			wantSubstr: "Error: path is required",
		},
		{
			name:       "missing body",
			args:       `{"path": "/j.md", "expected_version": 1}`,
			wantSubstr: "Error: body is required",
		},
		{
			name:       "store error",
			args:       `{"path": "/j.md", "body": "text", "expected_version": 1}`,
			store:      mockStore{appendErr: errors.New("boom")},
			wantSubstr: "Error: boom",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewAppendTool(&tt.store)
			result := tool.Execute(context.Background(), toolCall("memory_append", tt.args))
			assertResult(t, result, tt.wantSubstr)
		})
	}
}

// TestAppendTool_Validator — same contract as PublishTool, separate
// surface so a regression in either tool's hook plumbing fails on its
// own row instead of hiding behind shared coverage.
func TestAppendTool_Validator(t *testing.T) {
	t.Run("validator error blocks append", func(t *testing.T) {
		s := &mockStore{appendDoc: kitmemory.Document{Path: "/x.md", Version: 2}}
		v := func(string, string) error { return errors.New("path is read-only") }
		tool := NewAppendTool(s, WithValidator(v))
		result := tool.Execute(context.Background(), toolCall("memory_append",
			`{"path": "/x.md", "body": "extra", "expected_version": 1}`))
		assertContains(t, result.Content, "path is read-only")
		if !result.IsError {
			t.Errorf("validator rejection must set IsError")
		}
		if s.lastAppendPath != "" {
			t.Errorf("validator error must block store call; last append path = %q", s.lastAppendPath)
		}
	})

	t.Run("validator allows append", func(t *testing.T) {
		s := &mockStore{appendDoc: kitmemory.Document{Path: "/x.md", Version: 2}}
		v := func(string, string) error { return nil }
		tool := NewAppendTool(s, WithValidator(v))
		result := tool.Execute(context.Background(), toolCall("memory_append",
			`{"path": "/x.md", "body": "extra", "expected_version": 1}`))
		assertContains(t, result.Content, "Appended to /x.md")
	})
}

func TestListTool(t *testing.T) {
	tests := []struct {
		name       string
		args       string
		store      mockStore
		wantSubstr string
	}{
		{
			name:       "success with results",
			args:       `{"path": "/"}`,
			store:      mockStore{listPaths: []string{"/index.md", "/journal.md", "/arch.md"}},
			wantSubstr: "/index.md\n/journal.md\n/arch.md",
		},
		{
			name:       "empty results",
			args:       `{"path": "/empty/"}`,
			store:      mockStore{listPaths: nil},
			wantSubstr: "No documents found.",
		},
		{
			name:       "missing path",
			args:       `{}`,
			wantSubstr: "Error: path is required",
		},
		{
			name:       "store error",
			args:       `{"path": "/"}`,
			store:      mockStore{listErr: kitmemory.ErrServer},
			wantSubstr: "Error: memory: server error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewListTool(&tt.store)
			result := tool.Execute(context.Background(), toolCall("memory_list", tt.args))
			assertResult(t, result, tt.wantSubstr)
		})
	}
}

func TestToolsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	store := &mockStore{}

	cases := []struct {
		tool agent.Tool
		args string
	}{
		{NewFetchTool(store), `{"path": "/x.md"}`},
		{NewPublishTool(store), `{"path": "/x.md", "body": "b", "expected_version": 0}`},
		{NewAppendTool(store), `{"path": "/x.md", "body": "b", "expected_version": 1}`},
		{NewListTool(store), `{"path": "/"}`},
	}

	for _, tc := range cases {
		def := tc.tool.Definition()
		t.Run(def.Function.Name, func(t *testing.T) {
			result := tc.tool.Execute(ctx, toolCall(def.Function.Name, tc.args))
			assertResult(t, result, "Error: agent canceled")
		})
	}
}

var sectionTestDoc = `# Project

## Current State

Building memory integration.
All tests pass.

## Next Steps

Ship it.
Release v1.

## Done

Nothing yet.
`

var sectionTestHierarchical = `# Phase 1: Core
## Goal: Editor
### Plan: Buffer
#### Task: Line array
#### Task: Undo/redo
### Plan: Cursor
## Goal: Rendering
# Phase 2: Agent
## Goal: LLM Loop
`

var extractSectionTests = []struct {
	name       string
	doc        string
	section    string
	wantFound  bool
	wantSubstr string
	wantAbsent string
}{
	{"exact match level 2", sectionTestDoc, "Current State", true, "Building memory", "Ship it"},
	{"case insensitive", sectionTestDoc, "next steps", true, "Release v1", "Building memory"},
	{"last section", sectionTestDoc, "Done", true, "Nothing yet", ""},
	{"not found", sectionTestDoc, "Nonexistent", false, "", ""},
	{"level 1 includes subsections", sectionTestHierarchical, "Phase 1: Core", true, "Task: Undo/redo", "Phase 2"},
	{"level 2 includes level 3+4", sectionTestHierarchical, "Goal: Editor", true, "Task: Line array", "Goal: Rendering"},
	{"level 3 includes level 4", sectionTestHierarchical, "Plan: Buffer", true, "Task: Undo/redo", "Plan: Cursor"},
	{"level 4 leaf", sectionTestHierarchical, "Task: Line array", true, "Task: Line array", "Task: Undo"},
	{"stops at same level", sectionTestHierarchical, "Goal: Rendering", true, "Goal: Rendering", "LLM Loop"},
}

func TestExtractSection(t *testing.T) {
	for _, tt := range extractSectionTests {
		t.Run(tt.name, func(t *testing.T) {
			section, ok := extractSection(tt.doc, tt.section)
			if ok != tt.wantFound {
				t.Fatalf("found=%v, want %v", ok, tt.wantFound)
			}
			if !ok {
				return
			}
			if tt.wantSubstr != "" && !strings.Contains(section, tt.wantSubstr) {
				t.Errorf("section should contain %q, got:\n%s", tt.wantSubstr, section)
			}
			if tt.wantAbsent != "" && strings.Contains(section, tt.wantAbsent) {
				t.Errorf("section should not contain %q, got:\n%s", tt.wantAbsent, section)
			}
		})
	}
}

func TestListSections(t *testing.T) {
	t.Run("flat", func(t *testing.T) {
		doc := "# Title\n\n## Alpha\n\nContent.\n\n## Beta\n\nMore.\n"
		result := listSections(doc)
		if !strings.Contains(result, "- Title") {
			t.Errorf("expected Title, got:\n%s", result)
		}
		if !strings.Contains(result, "  - Alpha") {
			t.Errorf("expected indented Alpha, got:\n%s", result)
		}
		if !strings.Contains(result, "  - Beta") {
			t.Errorf("expected indented Beta, got:\n%s", result)
		}
	})

	t.Run("hierarchical indent", func(t *testing.T) {
		doc := "# Phase 1\n## Goal: Editor\n### Plan: Buffer\n#### Task: Undo\n"
		result := listSections(doc)
		if !strings.Contains(result, "- Phase 1\n") {
			t.Errorf("level 1 should have no indent, got:\n%s", result)
		}
		if !strings.Contains(result, "  - Goal: Editor\n") {
			t.Errorf("level 2 should have 2-space indent, got:\n%s", result)
		}
		if !strings.Contains(result, "    - Plan: Buffer\n") {
			t.Errorf("level 3 should have 4-space indent, got:\n%s", result)
		}
		if !strings.Contains(result, "      - Task: Undo\n") {
			t.Errorf("level 4 should have 6-space indent, got:\n%s", result)
		}
	})

	t.Run("empty", func(t *testing.T) {
		result := listSections("No headings here.")
		if result != "(no sections found)" {
			t.Errorf("expected no sections message, got: %q", result)
		}
	})

	// A long list drops its deepest level first: what is listed can be
	// fetched to see the rest.
	t.Run("deep levels left out", func(t *testing.T) {
		var doc strings.Builder
		doc.WriteString("# Title\n## Part A\n")
		for i := range 200 {
			fmt.Fprintf(&doc, "### Deep heading %03d\n", i)
		}
		doc.WriteString("## Part B\n")
		result := listSections(doc.String())
		if !strings.Contains(result, "  - Part A\n  - Part B\n") || strings.Contains(result, "Deep heading") {
			t.Errorf("want parts listed and deep headings left out, got:\n%s", result)
		}
		if !strings.Contains(result, "(200 more headings not listed") {
			t.Errorf("want the count of left-out headings, got:\n%s", result)
		}
	})

	t.Run("shallowest level cut", func(t *testing.T) {
		var doc strings.Builder
		for i := range 300 {
			fmt.Fprintf(&doc, "# Top heading %03d\n", i)
		}
		result := listSections(doc.String())
		listed := strings.Count(result, "- Top heading")
		if listed == 0 || listed == 300 || len(result) > maxSectionsBytes+100 {
			t.Fatalf("want a cut list within the cap, got %d entries, %d bytes", listed, len(result))
		}
		if !strings.Contains(result, fmt.Sprintf("(%d more headings not listed", 300-listed)) {
			t.Errorf("want the count of left-out headings, got tail:\n%s", result[len(result)-120:])
		}
	})
}

// TestExtractSectionExact: a section comes back as written, not with
// its lines spaced apart.
func TestExtractSectionExact(t *testing.T) {
	got, ok := extractSection("# A\nx\n## A1\ny\n# B\nz\n", "A")
	if want := "# A\nx\n## A1\ny\n"; !ok || got != want {
		t.Errorf("extractSection = %q, %v; want %q", got, ok, want)
	}
}

func TestToolDefinitions(t *testing.T) {
	store := &mockStore{}
	tools := []struct {
		name string
		tool agent.Tool
	}{
		{"memory_fetch", NewFetchTool(store)},
		{"memory_publish", NewPublishTool(store)},
		{"memory_append", NewAppendTool(store)},
		{"memory_list", NewListTool(store)},
	}

	for _, tt := range tools {
		t.Run(tt.name, func(t *testing.T) {
			def := tt.tool.Definition()
			if def.Function.Name != tt.name {
				t.Errorf("name: got %q, want %q", def.Function.Name, tt.name)
			}
			if def.Type != "function" {
				t.Errorf("type: got %q, want %q", def.Type, "function")
			}
			if def.Function.Description == "" {
				t.Error("description is empty")
			}
			if len(def.Function.Parameters.Required) == 0 {
				t.Error("no required parameters")
			}
		})
	}
}

// TestTools_SatisfyContract verifies each of the four memory tools
// conforms to the [kit.Tool] contract.
func TestTools_SatisfyContract(t *testing.T) {
	store := &mockStore{}
	t.Run("FetchTool", func(t *testing.T) {
		contracttest.Tool(t, func() kit.Tool { return NewFetchTool(store) })
	})
	t.Run("PublishTool", func(t *testing.T) {
		contracttest.Tool(t, func() kit.Tool { return NewPublishTool(store) })
	})
	t.Run("AppendTool", func(t *testing.T) {
		contracttest.Tool(t, func() kit.Tool { return NewAppendTool(store) })
	})
	t.Run("ListTool", func(t *testing.T) {
		contracttest.Tool(t, func() kit.Tool { return NewListTool(store) })
	})
}
