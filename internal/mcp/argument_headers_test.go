package mcp

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

func TestToolArgumentHeaders(t *testing.T) {
	const schema = `{"properties":{
		"label":{"type":"string","x-mcp-header":"Label"},
		"nested":{"properties":{"count":{"type":"integer","x-mcp-header":"Count"}}},
		"flag":{"type":"boolean","x-mcp-header":"Flag"},
		"optional":{"type":"integer","x-mcp-header":"Optional"}
	}}`
	headers, err := ToolArgumentHeaders(json.RawMessage(schema))
	if err != nil {
		t.Fatal(err)
	}
	got, err := ToolArgumentHeaderValues(headers, json.RawMessage(`{"label":" 東京 ","nested":{"count":71.00e-0},"flag":false}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"Mcp-Param-Label": EncodeHeaderValue(" 東京 "), "Mcp-Param-Count": "71", "Mcp-Param-Flag": "false"}
	if !maps.Equal(got, want) {
		t.Fatalf("headers = %v, want %v", got, want)
	}

	for _, raw := range []string{
		`{"properties":{"a":{"type":"integer","x-mcp-header":"Count"},"b":{"type":"boolean","x-mcp-header":"COUNT"}}}`,
		`{"properties":{"a":{"type":"number","x-mcp-header":"Count"}}}`,
		`{"properties":{"a":{"type":"string","x-mcp-header":"Bad Name"}}}`,
		`{"properties":{"a":{"allOf":[{"type":"integer","x-mcp-header":"Count"}]}}}`,
		`{"properties":{"a":{"items":{"properties":{"count":{"type":"integer","x-mcp-header":"Count"}}}}}}`,
		`{"$defs":{"a":{"type":"integer","x-mcp-header":"Count"}}}`,
	} {
		if _, err := ToolArgumentHeaders(json.RawMessage(raw)); err == nil {
			t.Errorf("invalid schema accepted: %s", raw)
		}
	}
	for _, raw := range []string{`{"nested":{"count":9007199254740992}}`, `{"nested":{"count":1.5}}`, `{"nested":{"count":1e1000000000}}`, `{"label":null}`} {
		if _, err := ToolArgumentHeaderValues(headers, json.RawMessage(raw)); err == nil {
			t.Errorf("invalid argument accepted: %s", raw)
		}
	}
}

func FuzzToolArgumentHeaders(f *testing.F) {
	f.Add(`{"properties":{"region":{"type":"string","x-mcp-header":"Region"}}}`, `{"region":"us-east-1"}`)
	f.Add(`{"items":{"type":"integer","x-mcp-header":"Bad"}}`, `{}`)
	f.Add(`{"properties":{"n":{"type":"integer","x-mcp-header":"Count"}}}`, `{"n":1.0e+2}`)
	f.Fuzz(func(t *testing.T, schema, args string) {
		plan, err := ToolArgumentHeaders(json.RawMessage(schema))
		if err != nil {
			return
		}
		headers, err := ToolArgumentHeaderValues(plan, json.RawMessage(args))
		if err != nil {
			return
		}
		for k, v := range headers {
			if !strings.HasPrefix(k, ArgumentHeaderPrefix) || !fieldName(k) ||
				strings.ContainsAny(v, "\r\n") {
				t.Fatalf("invalid header for wire: %q %q", k, v)
			}
		}
	})
}
