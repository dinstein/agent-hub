package discovery

import (
	"cmp"
	"slices"
	"strings"

	"github.com/dinstein/agent-hub/internal/discovery/toolsig"
)

// Lexical ranker weights (KEEP the lexical ranker;
// the compact signature and describe-in-two-steps layers of 7.2 sit on top
// of its OUTPUT, they do not replace the engine).
//
// Scores are integers on purpose. Float scores would make "equal score"
// depend on accumulation order, and the tie-break rule (score desc, exposed
// name asc) is a golden-tested contract — it must be exactly decidable.
const (
	weightName   = 10 // the raw tool name: what the agent is actually after
	weightServer = 4  // the server id: useful disambiguation, weak signal
	weightDesc   = 2  // the description: broad recall, lots of noise

	exactFactor  = 3 // token equality
	prefixFactor = 1 // query token is a prefix of an indexed token

	// coverageBonus rewards matching MORE DISTINCT query terms, so a tool
	// hit by both words of "read file" outranks one hit twice by "read".
	coverageBonus = 5

	// minPrefixLen keeps one-letter query tokens from matching everything.
	minPrefixLen = 2

	// ConfidenceThreshold is the score at or above which a top result is
	// considered CONFIDENT. Calibration: one exact tool-name token match
	// scores weightName*exactFactor + coverageBonus = 35; a description-only
	// exact match scores 11 and a bare name-prefix match 15. So "confident"
	// means "the query literally named the tool". SearchGuard refuses to
	// escalate below this line (docs/flows.md: low confidence does not escalate).
	//
	// The score alone cannot keep that promise: three description-only exact
	// matches sum to 33. So the line is crossed only by a candidate with an
	// exact token match in its tool NAME (scored.named); any other top result
	// reaches the guard as zero (confidenceOf).
	ConfidenceThreshold = 30
)

// coverageNeeded is the precision floor: how many of n query terms a tool
// must match to be a candidate at all — two thirds, rounded up (1→1, 2→2,
// 3→2, 4→3). Before it, any single term qualified, so a four-word query
// returned every tool that shared one word with it and ranked an unrelated
// tool first whenever that word happened to sit in its name.
func coverageNeeded(n int) int { return (2*n + 2) / 3 }

// toolIndex is the per-tool token index, built once per Surface.
type toolIndex struct {
	name   tokenSet
	server tokenSet
	desc   tokenSet
	// spaceless reports text in a script written without spaces in any
	// field: only then do the query's spaceless terms count toward this
	// tool's coverage (cjk.go).
	spaceless bool
}

// tokenSet holds a field's tokens three ways: a set for exact lookup, a
// sorted, deduplicated slice for prefix scanning, and the set of their stems.
// Sorting makes the prefix scan short-circuit and, more importantly, makes it
// order-independent.
type tokenSet struct {
	set    map[string]bool
	sorted []string
	stems  map[string]bool
}

func newTokenSet(tokens []string) tokenSet {
	ts := tokenSet{set: make(map[string]bool, len(tokens)), stems: make(map[string]bool, len(tokens))}
	for _, t := range tokens {
		if ts.set[t] {
			continue
		}
		ts.set[t] = true
		ts.sorted = append(ts.sorted, t)
		ts.stems[stem(t)] = true
	}
	slices.Sort(ts.sorted)
	return ts
}

// hasExact reports token equality.
func (ts tokenSet) hasExact(tok string) bool { return ts.set[tok] }

// hasStem reports that tok and some indexed token reduce to the same stem.
func (ts tokenSet) hasStem(tok string) bool { return ts.stems[stem(tok)] }

// stemSuffixes are tried longest first; the first whose removal leaves at
// least minStemLen bytes is removed, and only that one.
var stemSuffixes = []string{
	"ations", "ation", "ating", "ated", "ates", "ings", "ions",
	"ate", "ing", "ion", "ers", "es", "ed", "er", "s", "e",
}

// minStemLen keeps short words whole: "uses" must not become "us", and
// "file" / "files" meet at "file" because "fil" is too short to be a stem.
const minStemLen = 4

// stem strips one English inflection or -ate/-ation suffix, so that the
// forms an agent writes meet the forms a description uses: searching and
// search, generation and generate, creates and creation, files and file.
// Prefix matching covers only the case where the query is the shorter word;
// with a coverage floor in force, "searching the web" finding nothing because
// searching is not a prefix of search was the cost of having no stems at all.
//
// It is a stripper, not a stemmer, and errs toward merging: state and station
// both reduce to "stat". That is why a stem match scores as a prefix match
// (weak) and never counts as naming a tool (confidenceOf). Non-ASCII tokens
// are returned whole.
func stem(tok string) string {
	for i := 0; i < len(tok); i++ {
		if tok[i] >= 0x80 {
			return tok
		}
	}
	for _, suf := range stemSuffixes {
		if strings.HasSuffix(tok, suf) && len(tok)-len(suf) >= minStemLen {
			return tok[:len(tok)-len(suf)]
		}
	}
	return tok
}

// hasPrefix reports whether any indexed token starts with tok. Binary
// search finds the first candidate; only the run of tokens sharing the
// prefix is examined.
func (ts tokenSet) hasPrefix(tok string) bool {
	if len(tok) < minPrefixLen {
		return false
	}
	i, _ := slices.BinarySearch(ts.sorted, tok)
	return i < len(ts.sorted) && len(ts.sorted[i]) >= len(tok) && ts.sorted[i][:len(tok)] == tok
}

// buildIndex tokenises every visible tool once. Descriptions are truncated
// at MaxDescriptionTokens tokens: a hostile server must not be able to make
// every search expensive.
//
// It also WARMS the compact-signature cache (docs/subsystems/exposure.md, "warm during catalog indexing"):
// rendering happens here, at surface-build time, so the first search of a
// session pays a map lookup instead of N schema walks. The cache is
// fingerprint-keyed, so a rebuild after a scope change re-warms nothing that
// did not actually change.
func (s *Surface) buildIndex() {
	s.index = make([]toolIndex, len(s.tools))
	sigs := toolsig.Shared()
	for i, t := range s.tools {
		name, nsp := indexTokens(tokenize(t.RawTool, 0))
		server, ssp := indexTokens(tokenize(t.ServerID, 0))
		desc, dsp := indexTokens(tokenize(t.Def.Description, MaxDescriptionTokens))
		s.index[i] = toolIndex{
			name:      newTokenSet(name),
			server:    newTokenSet(server),
			desc:      newTokenSet(desc),
			spaceless: nsp || ssp || dsp,
		}
		sigs.OfNamed(t.Exposed, t.Def)
	}
}

// scoreTool scores one indexed tool against the query's content terms.
// Per term, each field contributes at most once (exact beats prefix within a
// field, fields sum across each other) — occurrence counts are ignored, so
// padding a description with repetitions buys nothing.
//
// Two floors decide candidacy before any score is returned: the tool must
// match coverageNeeded of the terms that count for it, and unless it matches
// every one of them, at least one match must be in its name or its server id.
// A tool the query reaches only through its description, and only in part,
// is a tool that does something else. Spaceless terms (cjk.go) count only for
// a tool that has such text.
//
// named reports an EXACT term match in the tool name — the only evidence
// confidenceOf accepts.
func scoreTool(idx toolIndex, terms []string) (score int, named bool) {
	matched, onName, counted := 0, false, 0
	for _, tok := range terms {
		if !idx.spaceless && spacelessToken(tok) {
			continue // not counted: this tool has no such script to match
		}
		counted++
		n := fieldScore(idx.name, tok, weightName)
		sv := fieldScore(idx.server, tok, weightServer)
		part := n + sv + fieldScore(idx.desc, tok, weightDesc)
		if part == 0 {
			continue
		}
		matched++
		score += part
		onName = onName || n > 0 || sv > 0
		named = named || n == weightName*exactFactor
	}
	if matched == 0 || matched < coverageNeeded(counted) {
		return 0, false
	}
	if matched < counted && !onName {
		return 0, false
	}
	return score + matched*coverageBonus, named
}

// confidenceOf is the score SearchGuard judges a top result by: its own
// score when the query named the tool exactly, zero otherwise. Ranking and
// the reported score are untouched; only the guard's evidence is narrowed,
// because an escalation turns a guess into an instruction.
func confidenceOf(c scored) int {
	if !c.named {
		return 0
	}
	return c.score
}

func fieldScore(ts tokenSet, tok string, weight int) int {
	if spacelessToken(tok) {
		return spacelessFieldScore(ts, tok, weight)
	}
	switch {
	case ts.hasExact(tok):
		return weight * exactFactor
	case ts.hasPrefix(tok), ts.hasStem(tok):
		return weight * prefixFactor
	default:
		return 0
	}
}

// scored is one ranked candidate before budget projection.
type scored struct {
	tool  Tool
	score int
	named bool // an exact term match in the tool name (confidenceOf)
}

// rank scores every visible tool and returns the matches in the frozen
// order: score DESCENDING, then exposed name ASCENDING. Zero-score tools
// are dropped — a search must not recommend something it has no reason to
// believe in. Exposed names are unique, so the order is a total order: the
// same inputs always produce byte-identical output.
func (s *Surface) rank(q Query) []scored {
	out := make([]scored, 0, 8)
	for i, t := range s.tools {
		if sc, named := scoreTool(s.index[i], q.Terms); sc > 0 {
			out = append(out, scored{tool: t, score: sc, named: named})
		}
	}
	slices.SortFunc(out, func(a, b scored) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c // descending by score
		}
		return strings.Compare(a.tool.Exposed, b.tool.Exposed)
	})
	return out
}
