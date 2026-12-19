/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package toolkit

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// ErrInvalidArguments is carried in the Result.Err of a call refused because
// its arguments do not fit the tool's schema (see CheckArguments). The tool
// was not run.
var ErrInvalidArguments = errors.New("invalid tool arguments")

// rawArgument is the key a provider keeps a call's arguments under when
// they did not decode as a JSON object.
const rawArgument = "raw"

// CheckArguments compares a call's arguments with a tool's JSON Schema (an
// object schema, as Tool.Parameters returns) and returns what is wrong, one
// line per problem, or nil when the call may run. It is what every call is
// checked against before its tool runs, so a call that cannot be meant runs
// nothing and the model is told exactly what to correct.
//
// It refuses only what a tool could not act on:
//
//   - arguments that were not a JSON object (a provider keeps the text it
//     could not decode under "raw", and the tool has no such argument);
//   - a required argument that is missing or null (the problem line carries
//     the argument's description, the tool's own words for what to pass);
//   - a value of a kind the declared type cannot be read from: a list or an
//     object where a string, number or boolean is declared; an object where
//     a list is declared; a list, number or boolean where an object is
//     declared; text that is not a number where a number is declared; text
//     that is not true or false where a boolean is declared.
//
// It is deliberately not a full JSON Schema validator. A number given as
// text, a single value where a list is declared, enums, ranges, patterns and
// nested values are left to the tool, which knows what it accepts. An
// argument the schema does not declare is not a problem. A schema it cannot
// read (nil, no properties) allows everything.
func CheckArguments(schema, args map[string]any) []string {
	props := asObject(schema["properties"])
	if raw, ok := args[rawArgument].(string); ok && len(args) == 1 {
		if _, declared := props[rawArgument]; !declared {
			return []string{"the arguments were not a valid JSON object: " + previewRunes(raw, 80)}
		}
	}
	var problems []string
	for _, name := range requiredNames(schema) {
		if v, ok := args[name]; !ok || v == nil {
			problem := fmt.Sprintf("%q is required", name)
			// The tool's own words for the argument say what to pass.
			if d := strings.TrimSpace(asText(asObject(props[name])["description"])); d != "" {
				problem += " (" + cutRunes(strings.TrimRight(d, "."), 160) + ")"
			}
			problems = append(problems, problem)
		}
	}
	names := make([]string, 0, len(args))
	for name := range args {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		v := args[name]
		if v == nil {
			continue
		}
		declared := asText(asObject(props[name])["type"])
		if declared == "" {
			// Undeclared, or a union of types: the tool's to read.
			continue
		}
		if got := mismatch(declared, v); got != "" {
			problems = append(problems, fmt.Sprintf("%q must be %s, not %s", name, typePhrase(declared), got))
		}
	}
	return problems
}

// requiredNames reads a schema's "required" list, whichever slice type a
// tool or a decoded JSON document gave it.
func requiredNames(schema map[string]any) []string {
	switch r := schema["required"].(type) {
	case []string:
		return r
	case []any:
		out := make([]string, 0, len(r))
		for _, v := range r {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// mismatch reports what v is when it cannot be read as declared, or "".
func mismatch(declared string, v any) string {
	kind := kindOf(v)
	if kind == "" {
		return ""
	}
	switch declared {
	case "string":
		if kind == "a list" || kind == "an object" {
			return kind
		}
	case "number", "integer":
		switch kind {
		case "a number":
		case "text":
			if _, err := strconv.ParseFloat(strings.TrimSpace(asText(v)), 64); err != nil {
				return "text that is not a number"
			}
		default:
			return kind
		}
	case "boolean":
		switch kind {
		case "a boolean":
		case "text":
			if _, err := strconv.ParseBool(strings.TrimSpace(asText(v))); err != nil {
				return "text that is not true or false"
			}
		default:
			return kind
		}
	case "array":
		if kind == "an object" {
			return kind
		}
	case "object":
		if kind == "a list" || kind == "a number" || kind == "a boolean" {
			return kind
		}
	}
	return ""
}

// kindOf names the JSON kind of a decoded value.
func kindOf(v any) string {
	switch v.(type) {
	case json.Number:
		return "a number"
	case string:
		return "text"
	case bool:
		return "a boolean"
	case map[string]any:
		return "an object"
	case []any:
		return "a list"
	}
	k := reflect.ValueOf(v).Kind()
	if k >= reflect.Int && k <= reflect.Float64 && k != reflect.Uintptr {
		return "a number"
	}
	if k == reflect.Slice || k == reflect.Array {
		return "a list"
	}
	if k == reflect.Map || k == reflect.Struct {
		return "an object"
	}
	// Anything else a host built: not ours to judge.
	return ""
}

func typePhrase(declared string) string {
	switch declared {
	case "string":
		return "text"
	case "integer":
		return "a whole number"
	case "number":
		return "a number"
	case "boolean":
		return "true or false"
	case "array":
		return "a list"
	case "object":
		return "an object"
	}
	return declared
}

// invalidArgumentsText is what the model is told about a refused call: what
// is wrong, and the arguments the tool takes, so one correction is enough.
func invalidArgumentsText(name string, schema map[string]any, problems []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The call to %s was not run: %s.", name, strings.Join(problems, "; "))
	if expected := expectedArguments(schema); expected != "" {
		b.WriteString(" It takes: ")
		b.WriteString(expected)
		b.WriteString(".")
	}
	b.WriteString(" Correct the arguments and call it again.")
	return b.String()
}

// expectedArguments lists a schema's arguments as "name (type, required)",
// required ones first, each group by name.
func expectedArguments(schema map[string]any) string {
	props := asObject(schema["properties"])
	if len(props) == 0 {
		return ""
	}
	required := map[string]bool{}
	for _, name := range requiredNames(schema) {
		required[name] = true
	}
	names := make([]string, 0, len(props))
	for name := range props {
		names = append(names, name)
	}
	sort.Slice(names, func(i, j int) bool {
		if required[names[i]] != required[names[j]] {
			return required[names[i]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, 0, len(names))
	for _, name := range names {
		typ := asText(asObject(props[name])["type"])
		var notes []string
		if typ != "" {
			notes = append(notes, typ)
		}
		if required[name] {
			notes = append(notes, "required")
		}
		if len(notes) == 0 {
			parts = append(parts, name)
			continue
		}
		parts = append(parts, name+" ("+strings.Join(notes, ", ")+")")
	}
	return strings.Join(parts, ", ")
}

// asObject is v as a JSON object, or nil.
func asObject(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

// asText is v as a string, or "".
func asText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// cutRunes is s cut to at most n runes.
func cutRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// previewRunes is s cut to at most n runes, quoted.
func previewRunes(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return strconv.Quote(string(r[:n])) + "…"
	}
	return strconv.Quote(s)
}
