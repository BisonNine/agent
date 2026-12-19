/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package toolkit

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

var editSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"path":    map[string]any{"type": "string", "description": "The file to edit."},
		"line":    map[string]any{"type": "integer"},
		"backup":  map[string]any{"type": "boolean"},
		"tags":    map[string]any{"type": "array"},
		"options": map[string]any{"type": "object"},
		"end":     map[string]any{"type": []string{"integer", "string"}},
	},
	"required": []string{"path", "line"},
}

func TestCheckArguments(t *testing.T) {
	tests := []struct {
		name string
		args map[string]any
		want []string
	}{
		{"valid", map[string]any{"path": "a.txt", "line": float64(3)}, nil},
		{"valid with every kind", map[string]any{
			"path": "a.txt", "line": 3, "backup": true, "tags": []any{"x"}, "options": map[string]any{"k": "v"}, "end": "end",
		}, nil},
		{"undeclared argument is the tool's", map[string]any{"path": "a", "line": 1, "extra": []any{1}}, nil},
		{"number as text is the tool's", map[string]any{"path": "a", "line": "12"}, nil},
		{"json.Number", map[string]any{"path": "a", "line": json.Number("12")}, nil},
		{"boolean as text is the tool's", map[string]any{"path": "a", "line": 1, "backup": "true"}, nil},
		{"number for text is the tool's", map[string]any{"path": 7, "line": 1}, nil},
		{"one value for a list is the tool's", map[string]any{"path": "a", "line": 1, "tags": "x"}, nil},
		{"typed slice is a list", map[string]any{"path": "a", "line": 1, "tags": []string{"x"}}, nil},
		{"union type is the tool's", map[string]any{"path": "a", "line": 1, "end": []any{1}}, nil},
		{"missing required", map[string]any{"path": "a"}, []string{`"line" is required`}},
		{"null required", map[string]any{"path": nil, "line": 1}, []string{`"path" is required (The file to edit)`}},
		{"nothing given", nil, []string{`"path" is required (The file to edit)`, `"line" is required`}},
		{"list for text", map[string]any{"path": []any{"a"}, "line": 1}, []string{`"path" must be text, not a list`}},
		{"object for a number", map[string]any{"path": "a", "line": map[string]any{}}, []string{`"line" must be a whole number, not an object`}},
		{"text that is not a number", map[string]any{"path": "a", "line": "three"}, []string{`"line" must be a whole number, not text that is not a number`}},
		{"text that is not a boolean", map[string]any{"path": "a", "line": 1, "backup": "maybe"}, []string{`"backup" must be true or false, not text that is not true or false`}},
		{"object for a list", map[string]any{"path": "a", "line": 1, "tags": map[string]any{}}, []string{`"tags" must be a list, not an object`}},
		{"list for an object", map[string]any{"path": "a", "line": 1, "options": []any{}}, []string{`"options" must be an object, not a list`}},
		{"undecoded arguments", map[string]any{"raw": `{"path": "a.txt", "line": `}, []string{`the arguments were not a valid JSON object: "{\"path\": \"a.txt\", \"line\": "`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := CheckArguments(editSchema, tc.args); !slices.Equal(got, tc.want) {
				t.Fatalf("CheckArguments = %q, want %q", got, tc.want)
			}
		})
	}
}

// A schema that cannot be read allows everything, a "required" list decoded
// from JSON is read, and a tool that declares "raw" gets it.
func TestCheckArguments_Schemas(t *testing.T) {
	if got := CheckArguments(nil, map[string]any{"raw": "x"}); got == nil {
		t.Fatal("undecoded arguments passed a tool with no schema")
	}
	if got := CheckArguments(map[string]any{"type": "object"}, map[string]any{"anything": 1}); got != nil {
		t.Fatalf("a schema without properties refused %q", got)
	}
	decoded := map[string]any{"properties": map[string]any{"q": map[string]any{"type": "string"}}, "required": []any{"q"}}
	if got := CheckArguments(decoded, map[string]any{}); !slices.Equal(got, []string{`"q" is required`}) {
		t.Fatalf("decoded required list: got %q", got)
	}
	takesRaw := map[string]any{"properties": map[string]any{"raw": map[string]any{"type": "string"}}}
	if got := CheckArguments(takesRaw, map[string]any{"raw": "as given"}); got != nil {
		t.Fatalf("a tool with a raw argument was refused: %q", got)
	}
}

type argsTool struct {
	name   string
	schema map[string]any
	ran    *int
}

func (t argsTool) Name() string               { return t.name }
func (t argsTool) Description() string        { return "" }
func (t argsTool) Parameters() map[string]any { return t.schema }
func (t argsTool) Execute(context.Context, map[string]any) *Result {
	*t.ran++
	return SilentResult("ran")
}

// A call whose arguments do not fit is refused before the gate and before
// the tool: nothing runs, nothing is counted, and the model is told what is
// wrong and what the tool takes. A call that fits runs as before.
func TestSet_ExecuteRefusesInvalidArguments(t *testing.T) {
	ran := 0
	cat := New()
	if err := cat.AddEntries(Entry{Tool: argsTool{name: "file_edit", schema: editSchema, ran: &ran}}); err != nil {
		t.Fatal(err)
	}
	set := cat.Default()
	gated := 0
	gate := func(context.Context, Info) *Result { gated++; return nil }

	res := set.ExecuteGated(context.Background(), "file_edit", map[string]any{"path": "a.txt"}, nil, gate)
	if !res.IsError || !errors.Is(res.Err, ErrInvalidArguments) {
		t.Fatalf("result = %+v, want an ErrInvalidArguments error", res)
	}
	if IsExpectedRefusal(res.Err) {
		t.Fatal("invalid arguments are the model's mistake, not a configured refusal")
	}
	for _, want := range []string{"file_edit was not run", `"line" is required`, "path (string, required)", "line (integer, required)", "backup (boolean)"} {
		if !strings.Contains(res.ForLLM, want) {
			t.Fatalf("message %q does not contain %q", res.ForLLM, want)
		}
	}
	if ran != 0 || gated != 0 {
		t.Fatalf("tool ran %d times and the gate was asked %d times, want 0 and 0", ran, gated)
	}
	for _, s := range set.Stats() {
		if s.Name == "file_edit" && s.Calls != 0 {
			t.Fatalf("a refused call was counted: %+v", s)
		}
	}

	res = set.ExecuteGated(context.Background(), "file_edit", map[string]any{"path": "a.txt", "line": float64(2)}, nil, gate)
	if res.IsError || ran != 1 || gated != 1 {
		t.Fatalf("valid call: result %+v, ran %d, gated %d", res, ran, gated)
	}
}
