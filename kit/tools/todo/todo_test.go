package todo

import (
	"context"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
)

// call runs the tool with arguments.
func call(arguments string) (string, bool) {
	res := Tool().Execute(context.Background(), llm.ToolCall{Function: llm.FunctionCall{Name: Name, Arguments: arguments}})
	return res.Content, res.IsError
}

// TestTool: a list is set and counted; one the tool refuses is an error
// the model reads, and Parse refuses the same.
func TestTool(t *testing.T) {
	good := `{"todos":[{"content":"read the code","status":"completed"},{"content":"fix it","status":"in_progress"},{"content":"test","status":"pending"}]}`
	if out, failed := call(good); failed || out != "The list is set: 1 of 3 steps done." {
		t.Errorf("a list = %q, failed %v", out, failed)
	}
	items, err := Parse(good)
	if err != nil || len(items) != 3 || items[1].Status != InProgress {
		t.Errorf("Parse = %+v, %v", items, err)
	}
	for name, bad := range map[string]string{
		"an unknown status": `{"todos":[{"content":"x","status":"later"}]}`,
		"no content":        `{"todos":[{"content":"  ","status":"pending"}]}`,
		"a step too long":   `{"todos":[{"content":"` + strings.Repeat("x", maxStep+1) + `","status":"pending"}]}`,
		"too many steps":    `{"todos":[` + strings.Repeat(`{"content":"x","status":"pending"},`, maxItems) + `{"content":"x","status":"pending"}]}`,
		"not json":          `{`,
	} {
		if _, failed := call(bad); !failed {
			t.Errorf("%s: the tool took it", name)
		}
		if _, err := Parse(bad); err == nil {
			t.Errorf("%s: Parse took it", name)
		}
	}
	if out, failed := call(`{"todos":[]}`); failed || !strings.Contains(out, "0 of 0") {
		t.Errorf("an empty list = %q, failed %v; want it cleared", out, failed)
	}
}
