package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

const ArgumentHeaderPrefix = "Mcp-Param-"

// ToolArgumentHeader binds a request header to an exact path in tool arguments.
type ToolArgumentHeader struct {
	name string
	path []string
	kind string
}

// ToolArgumentHeaders finds the HTTP header annotations in a tool schema.
// Invalid annotations fail closed: callers cannot advertise or use the tool
// as a modern HTTP tool if there is no unambiguous wire representation.
func ToolArgumentHeaders(raw json.RawMessage) ([]ToolArgumentHeader, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var schema any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&schema); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("expected one JSON schema")
	}
	var headers []ToolArgumentHeader
	err := scanToolHeaders(schema, nil, true, &headers, make(map[string]bool))
	return headers, err
}

func scanToolHeaders(node any, path []string, reachable bool, headers *[]ToolArgumentHeader, seen map[string]bool) error {
	switch schema := node.(type) {
	case []any:
		for _, child := range schema {
			if err := scanToolHeaders(child, nil, false, headers, seen); err != nil {
				return err
			}
		}
	case map[string]any:
		if value, present := schema["x-mcp-header"]; present {
			name, _ := value.(string)
			kind, _ := schema["type"].(string)
			key := strings.ToLower(name)
			if !reachable || len(path) == 0 || !fieldName(name) || seen[key] ||
				(kind != "string" && kind != "integer" && kind != "boolean") {
				return fmt.Errorf("invalid x-mcp-header annotation at %q", strings.Join(path, "."))
			}
			seen[key] = true
			*headers = append(*headers, ToolArgumentHeader{ArgumentHeaderPrefix + name, slices.Clone(path), kind})
		}
		for keyword, child := range schema {
			switch keyword {
			case "properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies":
				properties, _ := child.(map[string]any)
				for prop, sub := range properties {
					if err := scanToolHeaders(sub, append(path, prop), reachable && keyword == "properties", headers, seen); err != nil {
						return err
					}
				}
			case "allOf", "anyOf", "oneOf", "not", "if", "then", "else", "items", "prefixItems",
				"additionalItems", "additionalProperties", "propertyNames", "contains", "unevaluatedItems",
				"unevaluatedProperties", "contentSchema":
				if err := scanToolHeaders(child, nil, false, headers, seen); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func fieldName(s string) bool {
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			strings.ContainsRune("!#$%&'*+-.^`_|~", c):
		default:
			return false
		}
	}
	return s != ""
}

// ToolArgumentHeaderValues extracts and encodes only the schema-designated
// values present in the call. Invalid primitive values fail before the call.
func ToolArgumentHeaderValues(h []ToolArgumentHeader, args json.RawMessage) (map[string]string, error) {
	if len(h) == 0 || len(args) == 0 {
		return nil, nil
	}
	values := make(map[string]string, len(h))
	for _, field := range h {
		raw := args
		for _, part := range field.path {
			var object map[string]json.RawMessage
			if err := json.Unmarshal(raw, &object); err != nil {
				raw = nil
				break
			}
			raw = object[part]
			if len(raw) == 0 {
				break
			}
		}
		if len(raw) == 0 {
			continue
		}
		value, ok := formatArgumentHeader(field.kind, raw)
		if !ok {
			return nil, fmt.Errorf("tool argument %q must be a valid %s", strings.Join(field.path, "."), field.kind)
		}
		values[field.name] = EncodeHeaderValue(value)
	}
	return values, nil
}

func formatArgumentHeader(kind string, raw json.RawMessage) (string, bool) {
	switch kind {
	case "string":
		var value *string
		if json.Unmarshal(raw, &value) == nil && value != nil {
			return *value, true
		}
	case "boolean":
		value := string(raw)
		return value, value == "true" || value == "false"
	case "integer":
		return decimalArgumentHeader(string(raw))
	}
	return "", false
}

// decimalArgumentHeader accepts integral JSON numbers, including exponent
// notation, without rounding a fraction or expanding an unbounded exponent.
func decimalArgumentHeader(raw string) (string, bool) {
	if !json.Valid([]byte(raw)) {
		return "", false
	}
	negative := strings.HasPrefix(raw, "-")
	magnitude := strings.TrimPrefix(raw, "-")
	if magnitude == "" || magnitude[0] < '0' || magnitude[0] > '9' {
		return "", false
	}
	mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(magnitude), "e")
	whole, fraction, _ := strings.Cut(mantissa, ".")
	digits := strings.TrimLeft(whole+fraction, "0")
	if digits == "" {
		return "0", true
	}
	shift := -len(fraction)
	if hasExponent {
		e, err := strconv.Atoi(exponent)
		if err != nil || e < -len(raw) || e > len(raw)+16 {
			return "", false
		}
		shift += e
	}
	if shift < 0 {
		cut := len(digits) + shift
		if cut <= 0 || strings.Trim(digits[cut:], "0") != "" {
			return "", false
		}
		digits = digits[:cut]
		shift = 0
	}
	if len(digits)+shift > 16 {
		return "", false
	}
	value := digits + strings.Repeat("0", shift)
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || n > 1<<53-1 {
		return "", false
	}
	if negative {
		value = "-" + value
	}
	return value, true
}

type argumentHeadersKey struct{}

// WithReceivedToolArgumentHeaders carries an HTTP request's parameter headers
// across the in-process dispatcher. A non-nil empty map records that the
// request was modern HTTP even though the caller supplied no headers.
func WithReceivedToolArgumentHeaders(ctx context.Context, headers map[string][]string) context.Context {
	return context.WithValue(ctx, argumentHeadersKey{}, headers)
}

// ReceivedToolArgumentHeaders returns the modern HTTP edge metadata for a request.
func ReceivedToolArgumentHeaders(ctx context.Context) map[string][]string {
	headers, _ := ctx.Value(argumentHeadersKey{}).(map[string][]string)
	return headers
}

// CheckToolArgumentHeaders compares the supplied HTTP headers against the
// request body using the tool's advertised schema. Any mismatch fails closed.
func CheckToolArgumentHeaders(schema, args json.RawMessage, actual map[string][]string) *Error {
	if actual == nil {
		return nil
	}
	plan, err := ToolArgumentHeaders(schema)
	if err != nil {
		return &Error{Code: CodeInvalidParams, Message: "tool has an invalid HTTP argument schema"}
	}
	want, err := ToolArgumentHeaderValues(plan, args)
	if err != nil {
		return &Error{Code: CodeInvalidParams, Message: err.Error()}
	}
	for _, field := range plan {
		key := strings.ToLower(field.name)
		expected, present := want[field.name]
		values := actual[key]
		if !present && len(values) == 0 {
			continue
		}
		if !present || len(values) != 1 {
			return argumentHeaderMismatch(field.name)
		}
		value, ok := DecodeHeaderValue(values[0])
		if ok && field.kind == "integer" {
			value, ok = decimalArgumentHeader(value)
		}
		decoded, _ := DecodeHeaderValue(expected)
		if !ok || value != decoded {
			return argumentHeaderMismatch(field.name)
		}
	}
	// The loop above checked all expected names. Count the rest to reject
	// headers not designated by the selected tool's input schema.
	if len(actual) != len(want) {
		return &Error{Code: CodeHeaderMismatch, Message: "unexpected tool argument header"}
	}
	return nil
}

func argumentHeaderMismatch(name string) *Error {
	return &Error{Code: CodeHeaderMismatch, Message: name + " header is missing or disagrees with the tool arguments"}
}
