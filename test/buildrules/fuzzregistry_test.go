package buildrules

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestEveryFuzzTargetIsInTheMakefile keeps `make fuzz` honest.
//
// The Makefile carries FUZZ_TARGETS, a hand-written list of
// <package>:<FuzzName> pairs, because the target name alone is not enough to
// run one — `go test -fuzz` needs to be pointed at a package, and the
// targets do not all live in the same one. Nothing keeps that list in step
// with the tree.
//
// A target missing from it is the failure worth catching. `make ci` still
// runs its seed corpus, because that is just `go test`, so everything looks
// covered — but `make fuzz`, the deep sweep AGENTS.md tells you to run when
// you touch a parser that reads untrusted input, silently never reaches it.
// The guard is written, configured, and not in effect.
//
// The reverse direction is checked too: an entry naming a target that no
// longer exists makes `make fuzz` fail late, in the middle of a long run,
// on a package that cannot answer for it.
func TestEveryFuzzTargetIsInTheMakefile(t *testing.T) {
	root := repoRoot(t)
	declared := parseFuzzTargets(t, filepath.Join(root, "Makefile"))
	actual := findFuzzTargets(t, root)

	for pkgTarget, file := range actual {
		if _, ok := declared[pkgTarget]; !ok {
			t.Errorf("%s defines %s, which is not in the Makefile's FUZZ_TARGETS.\n"+
				"`make fuzz` will never run it, so its seed corpus is the only fuzzing it gets.\n"+
				"Add \"%s\" to FUZZ_TARGETS, describe it in the comment block above that list,\n"+
				"and name it in AGENTS.md beside the others.",
				file, pkgTarget, pkgTarget)
		}
	}
	for pkgTarget, line := range declared {
		if _, ok := actual[pkgTarget]; !ok {
			t.Errorf("Makefile line %d declares fuzz target %q, which no longer exists.\n"+
				"`make fuzz` would fail partway through a long run rather than at the top.",
				line, pkgTarget)
		}
	}
}

// TestAgentsMdNamesEveryFuzzTarget. AGENTS.md is where a contributor is told
// which parsers are guarded and to run a round when they touch one. A target
// its fuzzing section does not name is one nobody is told to run. Only that
// section is searched: a name that survives elsewhere in the file — a command
// example, a passing mention — tells nobody what the target guards.
func TestAgentsMdNamesEveryFuzzTarget(t *testing.T) {
	root := repoRoot(t)
	doc, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatalf("reading AGENTS.md: %v", err)
	}
	section := agentsFuzzSection(t, string(doc))
	for _, name := range namesMissingFrom(section, targetNames(findFuzzTargets(t, root))) {
		t.Errorf("AGENTS.md's fuzzing section does not mention the fuzz target %s, "+
			"so nobody is told it exists", name)
	}
}

// TestMakefileProseNamesEveryFuzzTarget keeps the FUZZ_TARGETS comment block
// — the inventory a contributor reads first, right above the list itself —
// from drifting the way it already had: it once named seven targets while
// FUZZ_TARGETS carried eight, so a reader trusting the prose undercounted
// what `make fuzz` actually runs. The prose is free text, so this only
// checks that every declared target's name appears in it; it cannot verify
// the wording, only that nothing was silently dropped.
//
// Only the comment block is searched. The list below it spells out every
// declared name by construction, so a search of the whole Makefile is a
// check that cannot fail — which is what this one was until it was scoped.
func TestMakefileProseNamesEveryFuzzTarget(t *testing.T) {
	root := repoRoot(t)
	path := filepath.Join(root, "Makefile")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the Makefile: %v", err)
	}
	prose := fuzzProse(t, string(data))
	for _, name := range namesMissingFrom(prose, targetNames(parseFuzzTargets(t, path))) {
		t.Errorf("Makefile's FUZZ_TARGETS declares %s, but the comment block above it "+
			"never names it, so a reader of that comment undercounts the list", name)
	}
}

// TestFuzzProseCheckCanFail is the failing case for the two prose checks
// above: a name present in FUZZ_TARGETS but absent from the comment must be
// reported, and a longer name that merely starts with it must not stand in
// for it.
func TestFuzzProseCheckCanFail(t *testing.T) {
	makefile := "# FuzzAlpha reads one thing\n" +
		"# FuzzBetaWide reads another\n" +
		"FUZZTIME ?= 60s\n" +
		"FUZZ_TARGETS := \\\n" +
		"\t./x:FuzzAlpha \\\n" +
		"\t./x:FuzzBeta\n"
	got := namesMissingFrom(fuzzProse(t, makefile), []string{"FuzzAlpha", "FuzzBeta"})
	if !slices.Equal(got, []string{"FuzzBeta"}) {
		t.Fatalf("missing names = %q, want [FuzzBeta]: the check reads the list itself, "+
			"or lets a longer name stand in for a shorter one", got)
	}
}

// fuzzProse returns the comment block that introduces FUZZ_TARGETS: the run
// of `#` lines above it, stepping over the variable assignments that sit
// between the two (FUZZTIME today).
func fuzzProse(t *testing.T, makefile string) string {
	t.Helper()
	lines := strings.Split(makefile, "\n")
	at := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, "FUZZ_TARGETS") })
	if at < 0 {
		t.Fatal("the Makefile has no FUZZ_TARGETS assignment")
	}
	i := at - 1
	for i >= 0 && strings.TrimSpace(lines[i]) != "" && !strings.HasPrefix(lines[i], "#") {
		i--
	}
	end := i + 1
	for i >= 0 && strings.HasPrefix(lines[i], "#") {
		i--
	}
	if i+1 == end {
		t.Fatal("no comment block sits above FUZZ_TARGETS; the Makefile's shape changed " +
			"and the prose check would silently pass forever")
	}
	return strings.Join(lines[i+1:end], "\n")
}

// agentsFuzzSection returns AGENTS.md's fuzzing bullet, up to the next
// heading.
func agentsFuzzSection(t *testing.T, doc string) string {
	t.Helper()
	const marker = "run a round of fuzzing"
	start := strings.Index(doc, marker)
	if start < 0 {
		t.Fatalf("AGENTS.md no longer contains %q; the fuzzing section moved "+
			"and this check would read nothing", marker)
	}
	section := doc[start:]
	if end := strings.Index(section, "\n## "); end >= 0 {
		section = section[:end]
	}
	return section
}

// targetNames strips the package from each "<pkg>:<Name>" key.
func targetNames[V any](targets map[string]V) []string {
	var names []string
	for pkgTarget := range targets {
		names = append(names, pkgTarget[strings.LastIndex(pkgTarget, ":")+1:])
	}
	slices.Sort(names)
	return names
}

// namesMissingFrom returns the names that text does not contain as a whole
// word, so FuzzScan is not satisfied by FuzzScanAuthParam.
func namesMissingFrom(text string, names []string) []string {
	var missing []string
	for _, name := range names {
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(text) {
			missing = append(missing, name)
		}
	}
	return missing
}

// repoRoot resolves the repository root from this package's directory
// (test/buildrules → ../..), the same way internal/depguardtest does.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatalf("resolving the repository root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("%s does not look like the repository root: %v", root, err)
	}
	return root
}

var fuzzTargetLine = regexp.MustCompile(`^\s*(\./\S+):(Fuzz\w+)\s*\\?\s*$`)

// parseFuzzTargets reads the FUZZ_TARGETS assignment, returning each
// "<pkg>:<Name>" pair mapped to the line it was declared on.
func parseFuzzTargets(t *testing.T, path string) map[string]int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the Makefile: %v", err)
	}
	out := map[string]int{}
	inList := false
	for i, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "FUZZ_TARGETS") {
			inList = true
			continue
		}
		if !inList {
			continue
		}
		m := fuzzTargetLine.FindStringSubmatch(line)
		if m == nil {
			break // the assignment ended
		}
		out[m[1]+":"+m[2]] = i + 1
	}
	if len(out) == 0 {
		t.Fatal("no FUZZ_TARGETS were parsed out of the Makefile; the assignment's shape changed " +
			"and this check would silently pass forever")
	}
	return out
}

var fuzzFunc = regexp.MustCompile(`(?m)^func (Fuzz\w+)\(`)

// findFuzzTargets walks the tree for fuzz functions, returning each
// "<pkg>:<Name>" pair mapped to the file that declares it. Package paths are
// spelled "./internal/..." to match the Makefile's own notation.
func findFuzzTargets(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	skip := []string{".git", "node_modules", "testdata", "frontend", "bin", "dist"}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if slices.Contains(skip, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		rel, rerr := filepath.Rel(root, filepath.Dir(path))
		if rerr != nil {
			return rerr
		}
		for _, m := range fuzzFunc.FindAllStringSubmatch(string(data), -1) {
			out["./"+filepath.ToSlash(rel)+":"+m[1]] = filepath.ToSlash(
				filepath.Join(rel, d.Name()))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking the tree: %v", err)
	}
	if len(out) == 0 {
		t.Fatal("no fuzz functions were found anywhere; the walk is broken, not the tree")
	}
	return out
}
