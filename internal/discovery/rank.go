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
	weightTitle  = 6  // the display title: the name in words, but never a handle
	weightServer = 4  // the server id: useful disambiguation, weak signal
	weightDesc   = 2  // the description: broad recall, lots of noise
	weightParam  = 1  // parameter names, descriptions, enum values: what it takes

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
	// matches sum to 33, and a term shared by two names lets a description
	// break the tie. So the line is crossed only by a query that IS one tool's
	// complete name (scored.named); any other top result reaches the guard as
	// zero (confidenceOf).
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
	title  tokenSet
	server tokenSet
	desc   tokenSet
	params tokenSet
	// spaceless reports text in a script written without spaces in any
	// field: only then do the query's spaceless terms count toward this
	// tool's coverage (cjk.go).
	spaceless bool
	// exposedName and rawName are the tool's exposed and raw names as
	// tokens, joined by one space (nameKey): what a query equal to a full
	// name is compared with, before any word of it is dropped.
	exposedName, rawName string
}

// nameKey is a name as the query parser sees it: tokenised, deduplicated
// like Query.Tokens, joined by one space. Two strings with the same key
// differ only in case and separators — "fs__read_file" and "FS read file".
func nameKey(tokens []string) string { return strings.Join(dedupTokens(tokens), " ") }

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
// Three spelling rules keep common plurals and participles from missing
// their base form: -ies becomes -y (queries, query); a bare -s is not taken
// from -ss or -us (process, status stay whole, so processes and statuses
// meet them through -es); and a doubled final consonant left by -ing, -ed or
// -er is undoubled (running, run; stopped, stop) unless it is l, s or z,
// which English doubles in the base itself (calling, call; passing, pass).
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
	if strings.HasSuffix(tok, "ies") && len(tok)-3 >= minStemLen-1 {
		return tok[:len(tok)-3] + "y"
	}
	for _, suf := range stemSuffixes {
		if !strings.HasSuffix(tok, suf) || len(tok)-len(suf) < minStemLen {
			continue
		}
		base := tok[:len(tok)-len(suf)]
		if suf == "s" && (strings.HasSuffix(base, "s") || strings.HasSuffix(base, "u")) {
			return tok
		}
		if suf == "ing" || suf == "ed" || suf == "er" {
			base = undouble(base)
		}
		return base
	}
	return tok
}

// undouble drops the second of a doubled final consonant (runn → run),
// except l, s and z, which the base form itself doubles.
func undouble(base string) string {
	n := len(base)
	if n < 2 || base[n-1] != base[n-2] {
		return base
	}
	if strings.IndexByte("aeiouylsz", base[n-1]) >= 0 {
		return base
	}
	return base[:n-1]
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
// at MaxDescriptionTokens tokens, titles at MaxTitleTokens and parameters at
// MaxParamTokens (fields.go): a hostile server must not be able to make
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
		name, nsp := indexTokens(indexWords(t.RawTool, 0))
		title, tsp := indexTokens(indexWords(titleOf(t.Def), MaxTitleTokens))
		server, ssp := indexTokens(indexWords(t.ServerID, 0))
		desc, dsp := indexTokens(indexWords(t.Def.Description, MaxDescriptionTokens))
		params, psp := indexTokens(paramTokens(t.Def.InputSchema))
		s.index[i] = toolIndex{
			name:        newTokenSet(name),
			title:       newTokenSet(title),
			server:      newTokenSet(server),
			desc:        newTokenSet(desc),
			params:      newTokenSet(params),
			spaceless:   nsp || tsp || ssp || dsp || psp,
			exposedName: nameKey(tokenize(t.Exposed, 0)),
			rawName:     nameKey(tokenize(t.RawTool, 0)),
		}
		sigs.OfNamed(t.Exposed, t.Def)
	}
}

// coverage counts how much of a set of terms one tool matched.
type coverage struct {
	matched int  // terms that matched some field
	counted int  // terms that count for this tool (cjk.go)
	onName  bool // some match was in the name, the title or the server id
}

// clears reports the two floors (scoreTool) for these terms.
func (c coverage) clears() bool {
	return c.matched > 0 && c.matched >= coverageNeeded(c.counted) &&
		(c.matched == c.counted || c.onName)
}

// termMatch is what matching a list of terms against one tool found.
type termMatch struct {
	score    int         // the field scores summed, before coverageBonus
	all      coverage    // every term
	script   [2]coverage // the ordinary terms [0] and the spaceless ones [1] apart
	nameTerm bool        // some ordinary term equals a token of the tool name
}

// matchTerms scores each term against each field. Per term, each field
// contributes at most once (exact beats prefix within a field, fields sum
// across each other) — occurrence counts are ignored, so padding a
// description with repetitions buys nothing. Spaceless terms (cjk.go) count
// only for a tool that has such text.
//
// nameTerm records only token EQUALITY on an ordinary term. A spaceless piece
// scores exact when its bigrams are all in the name, which is a substring
// test, not a name: 报告 is in both 读取报告 and 删除报告.
func matchTerms(idx toolIndex, terms []string) termMatch {
	var m termMatch
	for _, tok := range terms {
		sp := spacelessToken(tok)
		if sp && !idx.spaceless {
			continue // not counted: this tool has no such script to match
		}
		g := &m.script[0]
		if sp {
			g = &m.script[1]
		}
		m.all.counted++
		g.counted++
		n := fieldScore(idx.name, tok, weightName)
		ti := fieldScore(idx.title, tok, weightTitle)
		sv := fieldScore(idx.server, tok, weightServer)
		part := n + ti + sv + fieldScore(idx.desc, tok, weightDesc) +
			fieldScore(idx.params, tok, weightParam)
		if part == 0 {
			continue
		}
		m.all.matched++
		g.matched++
		m.score += part
		onName := n > 0 || ti > 0 || sv > 0
		m.all.onName = m.all.onName || onName
		g.onName = g.onName || onName
		m.nameTerm = m.nameTerm || (!sp && n == weightName*exactFactor)
	}
	return m
}

// scoreTool scores one indexed tool against the query's content terms.
//
// Two floors decide candidacy: the tool must match coverageNeeded of the
// terms that count for it, and unless it matches every one of them, at least
// one match must be in its name, its title or its server id. A tool the
// query reaches only through its description or parameters, and only in
// part, is a tool that does something else.
//
// A query mixing a spaceless script with ordinary words ("截图 screenshot")
// usually says one thing twice, so the floors also pass when either script's
// terms clear them alone. Without that the exemption was one-sided: a tool
// with no CJK text skipped the Chinese term, while a tool described only in
// Chinese still had to match the English word, and the perfect Chinese match
// was the one dropped.
//
// A tool that fails the floors but has a term equal to a token of its name
// is returned as a fallback (fallback true): rank offers fallbacks only when
// nothing cleared the floors. "take a screenshot of the page" matches one of
// its three content terms, screenshot, and a tool called capture_screenshot
// is still the answer to it.
//
// No term match names a tool, however exact: "report" is a token of both
// read_report and delete_report, and the descriptions would decide which
// one the guard ordered called. Only rank's full-name tiers name.
func scoreTool(idx toolIndex, terms []string) (score int, fallback bool) {
	m := matchTerms(idx, terms)
	if m.all.matched == 0 {
		return 0, false
	}
	score = m.score + m.all.matched*coverageBonus
	if !m.all.clears() && !m.script[0].clears() && !m.script[1].clears() {
		if !m.nameTerm {
			return 0, false
		}
		return score, true
	}
	return score, false
}

// confidenceOf is the score SearchGuard judges the top result by: its own
// score when it is named, zero otherwise. Ranking and the reported score are
// untouched; only the guard's evidence is narrowed, because an escalation
// turns a guess into an instruction. named means the query is one tool's
// complete name and no other's (rank), so the top is the only candidate the
// instruction could mean.
//
// A named top is reported at no less than ConfidenceThreshold: a complete,
// unique name is what "confident" means, and its own score can fall short
// for no reason that bears on that — a raw name of one CJK rune scores a
// weak 15, where the one-word ASCII name about scores 35.
func confidenceOf(cands []scored) int {
	if len(cands) == 0 || !cands[0].named {
		return 0
	}
	return max(cands[0].score, ConfidenceThreshold)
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
	tier  int  // tierLiteral … tierFallback: sorted before score
	named bool // the evidence confidenceOf accepts
}

// Tiers order candidates before their scores do. A query equal to a full
// name is a request for that tool, not a bag of words: "fs__read_file" must
// put fs__read_file ahead of fs__read_file_metadata, which outscores it on
// the same words plus a description, and "about" must find a tool named
// about although every word of it is a stop word.
//
// The literal tier comes first because nameKey is not injective: the
// handles fs__read_file and fs__read__file both key to "fs read file", and a
// query spelling one of them exactly must not get the other.
const (
	tierLiteral  = iota // the query, trimmed, is a tool's exposed name, byte for byte
	tierExposed         // the query is a tool's exposed name (nameKey)
	tierRaw             // the query is a tool's raw name
	tierTerms           // the query's content terms matched (scoreTool)
	tierFallback        // only an exact name term matched; offered when nothing else is
)

// rank scores every visible tool and returns the matches in the frozen
// order: tier ASCENDING, score DESCENDING, then exposed name ASCENDING.
// Zero-score tools are dropped — a search must not recommend something it
// has no reason to believe in. Exposed names are unique, so the order is a
// total order: the same inputs always produce byte-identical output.
//
// Fallbacks (scoreTool) are returned only when nothing else matched, so
// they never displace a candidate that cleared the floors, and are never
// named: a guard instruction must not rest on one word of three.
//
// A full-name match is scored on every token of the query, stop words
// included, with no floor, and is named only when it is the only match in
// its tier: two servers sharing a raw name stay an ambiguity the agent
// resolves, not one the tie-break resolves for it — and the exposed-key and
// raw-key tiers count as one for this, since both are the same query read
// as a complete name. Only full-name matches are ever named.
//
// literal is the query with surrounding space trimmed, compared for
// equality and not kept: the privacy rule on Query holds (query.go).
func (s *Surface) rank(q Query, literal string) []scored {
	key := strings.Join(q.Tokens, " ")
	out := make([]scored, 0, 8)
	var weak []scored
	inTier := [tierTerms]int{}
	for i, t := range s.tools {
		idx := s.index[i]
		tier := tierTerms
		switch {
		case literal == t.Exposed:
			tier = tierLiteral
		case key == idx.exposedName:
			tier = tierExposed
		case key == idx.rawName:
			tier = tierRaw
		}
		if tier != tierTerms {
			m := matchTerms(idx, q.Tokens)
			out = append(out, scored{tool: t, score: m.score + m.all.matched*coverageBonus, tier: tier})
			inTier[tier]++
			continue
		}
		switch sc, fallback := scoreTool(idx, q.Terms); {
		case fallback:
			weak = append(weak, scored{tool: t, score: sc, tier: tierFallback})
		case sc > 0:
			out = append(out, scored{tool: t, score: sc, tier: tierTerms})
		}
	}
	if len(out) == 0 {
		out = weak
	}
	// A literal match is unique (exposed names are), and names its tool. The
	// two key tiers name only together: a query that keys to one tool's
	// exposed name and to another's raw name ("read file" against read__file
	// and fs__read_file) is one query meaning two complete names.
	keyed := inTier[tierExposed] + inTier[tierRaw]
	for i := range out {
		switch out[i].tier {
		case tierLiteral:
			out[i].named = inTier[tierLiteral] == 1
		case tierExposed, tierRaw:
			out[i].named = keyed == 1
		}
	}
	slices.SortFunc(out, func(a, b scored) int {
		if c := cmp.Compare(a.tier, b.tier); c != 0 {
			return c
		}
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c // descending by score
		}
		return strings.Compare(a.tool.Exposed, b.tool.Exposed)
	})
	return out
}
