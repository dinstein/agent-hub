package main

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/dinstein/agent-hub/api"
)

// The GUI edits a server by reading api.ServerEntry, changing what the form
// shows and sending the WHOLE entry back. A key api.ServerEntry has and the
// frontend's ServerEntry type lacks is therefore one the form cannot carry
// back: tsc cannot see the Go side, and the Go side cannot see the form. This
// test is the join, so a field added to the api fails here until the frontend
// type names it — and once the type names it, tsc makes every literal,
// blankEntry included, set it.
func TestFrontendServerEntryNamesEveryAPIKey(t *testing.T) {
	src, err := os.ReadFile("frontend/src/types.ts")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile(`(?s)export interface ServerEntry \{(.*?)\n\}`).FindSubmatch(src)
	if block == nil {
		t.Fatal("frontend/src/types.ts no longer declares `export interface ServerEntry`")
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*(\w+)\??:`).FindAllSubmatch(block[1], -1) {
		keys[string(m[1])] = true
	}
	typ := reflect.TypeOf(api.ServerEntry{})
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		if !keys[name] {
			t.Errorf("api.ServerEntry has %q but the frontend ServerEntry type does not; "+
				"the GUI's wholesale update would clear it", name)
		}
	}
}
