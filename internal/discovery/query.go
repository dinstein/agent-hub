package discovery

import (
	"strings"
	"unicode"
)

// Query limits (docs/flows.md: "validate query (512B / 64 words)"). They bound the work
// one search can cost and, more importantly, keep an injected agent from
// smuggling a payload through the search path: the query is never echoed
// back and never logged, but it is still parsed, so its size is capped.
const (
	// MaxQueryBytes is the hard byte length limit of a raw query.
	MaxQueryBytes = 512
	// MaxQueryWords is the hard token count limit after tokenisation.
	MaxQueryWords = 64
	// MaxDescriptionTokens bounds how much of a tool description feeds the
	// index. A malicious server cannot make ranking arbitrarily expensive
	// by shipping a megabyte description; the tail is simply not indexed.
	MaxDescriptionTokens = 256
)

// Stable machine-readable error codes. Both codes and messages are frozen
// by golden tests: agents key retry logic off them (docs/conventions.md#engineering-conventions).
const (
	CodeQueryEmpty        = "query_empty"
	CodeQueryTooLong      = "query_too_long"
	CodeQueryTooManyWords = "query_too_many_words"
	CodeInvalidArgs       = "invalid_args"
	CodeUnknownTool       = "unknown_tool"
)

// Error is the typed meta-tool failure. Code is the stable machine-readable
// discriminator; Message is a fixed, deterministic sentence. Message NEVER
// contains the query text — only its measurements (see Validate).
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// newError builds a typed error; the constructor keeps all message text in
// one place so the golden test covers every phrasing.
func newError(code, msg string) *Error { return &Error{Code: code, Message: msg} }

// Query is a validated search query: the normalised token list plus the
// measurements the trace records. The raw text is deliberately NOT kept —
// nothing downstream of validation may reach it.
type Query struct {
	Tokens []string // lowercased, in query order, duplicates removed
	Terms  []string // Tokens without stop words: what the ranker matches
	Bytes  int      // raw byte length
	Words  int      // token count BEFORE deduplication
}

// stopWords are English function words an agent writes when it phrases a
// query as a sentence ("take a screenshot of the page"). They name no tool,
// yet nearly every description contains them, so matching them made every
// sentence-shaped query hit most of the catalogue — and, summed across three
// of them, cleared ConfidenceThreshold with no content word matched at all.
//
// The list is deliberately short and closed: only words that cannot be the
// point of a query. "list", "get", "all" and "new" stay out because each is a
// real verb or qualifier in some tool's name.
var stopWords = map[string]bool{
	"a": true, "an": true, "the": true,
	"to": true, "of": true, "for": true, "in": true, "on": true, "at": true,
	"by": true, "with": true, "from": true, "into": true, "about": true, "as": true,
	"and": true, "or": true,
	"i": true, "me": true, "my": true, "we": true, "our": true, "you": true, "your": true,
	"it": true, "its": true, "this": true, "that": true, "these": true, "those": true,
	"is": true, "are": true, "be": true, "do": true, "does": true,
	"please": true, "can": true, "could": true, "would": true, "should": true,
	"want": true, "need": true, "some": true, "tool": true, "tools": true,
}

// contentTerms drops stop words and cuts each spaceless run into its pieces
// (cjk.go), preserving order and dropping repeats. A query made only of stop
// words yields no terms and therefore matches nothing: reporting "no tool
// matches" is honest, ranking the catalogue by "the" is not.
func contentTerms(tokens []string) []string {
	out := make([]string, 0, len(tokens))
	for _, t := range tokens {
		switch {
		case spacelessToken(t):
			out = append(out, spacelessPieces(t)...)
		case !stopWords[t]:
			out = append(out, t)
		}
	}
	return dedupTokens(out)
}

// Validate parses and bounds-checks a raw query.
//
// Check order is fixed (empty → bytes → words) so a query that violates two
// limits always reports the same code. Byte length is checked on the raw
// string before tokenisation: an oversized query must be rejected without
// being fully processed.
func Validate(raw string) (Query, error) {
	q := Query{Bytes: len(raw)}
	if strings.TrimSpace(raw) == "" {
		return Query{}, newError(CodeQueryEmpty, "query must not be empty")
	}
	if q.Bytes > MaxQueryBytes {
		return Query{}, newError(CodeQueryTooLong,
			"query exceeds "+itoa(MaxQueryBytes)+" bytes (got "+itoa(q.Bytes)+")")
	}
	words := tokenize(raw, MaxQueryWords+1)
	q.Words = len(words)
	if q.Words > MaxQueryWords {
		return Query{}, newError(CodeQueryTooManyWords,
			"query exceeds "+itoa(MaxQueryWords)+" words")
	}
	q.Tokens = dedupTokens(words)
	if len(q.Tokens) == 0 {
		// Punctuation-only input: syntactically non-empty, semantically not
		// a query. Same code as empty — one recovery instruction, not two.
		return Query{}, newError(CodeQueryEmpty, "query must not be empty")
	}
	q.Terms = contentTerms(q.Tokens)
	return q, nil
}

// tokenize lowercases and splits on every non-alphanumeric rune, and inside
// a run of letters at a change of case that starts a word (camelBoundary).
// Tokens are kept whole otherwise; inflection is the ranker's business (stem
// in rank.go), applied to both sides at match time, so the trace's word
// count and the validation limits measure what the agent actually wrote.
// There is no synonym table.
//
// limit caps the number of tokens produced (0 = unlimited); callers pass
// limit+1 when they only need to know that a bound was exceeded.
func tokenize(s string, limit int) []string { return splitWords(s, limit, false) }

// indexWords is tokenize for text that is indexed rather than queried: a run
// split at a change of case is also kept whole, after its pieces. JavaScript
// indexes as java, script and javascript, so the query "javascript" — one
// lower-case word, with no case to split at — still finds it, as do
// "JavaScript" and "java script". The query side and the full-name keys stay
// split only, so a name and the query that spells it agree.
func indexWords(s string, limit int) []string { return splitWords(s, limit, true) }

// splitWords implements tokenize and indexWords. whole adds each run of
// letters and digits that was split into more than one word, whole, after
// its words; it counts toward limit like any token.
func splitWords(s string, limit int, whole bool) []string {
	var out []string
	var word, run []rune // the word being read, and the run it belongs to
	words := 0           // words already ended in this run
	emit := func(rs []rune) bool {
		out = append(out, string(rs))
		return limit <= 0 || len(out) < limit
	}
	flush := func() bool { // ends the word
		if len(word) == 0 {
			return true
		}
		words++
		ok := emit(word)
		word = word[:0]
		return ok
	}
	endRun := func() bool { // ends the word and the run
		if !flush() {
			return false
		}
		ok := true
		if whole && words > 1 {
			ok = emit(run)
		}
		run, words = run[:0], 0
		return ok
	}
	inSpaceless := false
	var prev, prev2 letterCase // the cases of the last two runes of word
	for _, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			if !endRun() {
				return out
			}
			prev, prev2 = caseNone, caseNone
			continue
		}
		// A spaceless script meeting another one is a word boundary
		// (cjk.go): "截图screenshot" is two tokens, not one.
		if sp := isSpaceless(r); sp != inSpaceless {
			if !endRun() {
				return out
			}
			inSpaceless = sp
			prev, prev2 = caseNone, caseNone
		}
		c := caseOf(r)
		switch camelBoundary(prev2, prev, c) {
		case splitBefore:
			if !flush() {
				return out
			}
		case splitBeforePrev:
			if len(word) < 2 {
				break // prev2 belonged to the word already flushed
			}
			last := word[len(word)-1]
			word = word[:len(word)-1]
			if !flush() {
				return out
			}
			word = append(word, last)
		}
		lr := unicode.ToLower(r)
		word = append(word, lr)
		run = append(run, lr)
		prev, prev2 = c, prev
	}
	endRun()
	return out
}

// letterCase classifies a rune for camelBoundary.
type letterCase uint8

const (
	caseNone  letterCase = iota // no rune yet, or a rune without case (most scripts)
	caseUpper                   // an upper- or title-case letter
	caseLower                   // a lower-case letter
	caseDigit                   // a decimal digit
)

func caseOf(r rune) letterCase {
	switch {
	case unicode.IsUpper(r), unicode.IsTitle(r):
		return caseUpper
	case unicode.IsLower(r):
		return caseLower
	case unicode.IsDigit(r):
		return caseDigit
	default:
		return caseNone
	}
}

// Where camelBoundary splits a word.
const (
	noSplit         = iota
	splitBefore     // before the current rune
	splitBeforePrev // before the previous rune, which begins the next word
)

// camelBoundary decides whether the current rune, of case cur, after runes
// of case prev and (before that) prev2, begins a new word. Tool names are
// written in camelCase and PascalCase as often as in snake_case, and a name
// kept as one token ("getticket") matched no query word, so the name, the
// heaviest field, scored only through a prefix of its first word.
//
// Two boundaries are recognised, and nothing else: an upper-case letter
// after a lower-case letter or a digit (getTicket, s3Bucket), and the last
// capital of an acronym when a lower-case letter follows it (HTTPRequest is
// HTTP and Request). An all-capital word (NOW, PM25) and a digit after a
// letter (oauth2, v2) stay whole.
func camelBoundary(prev2, prev, cur letterCase) int {
	switch {
	case cur == caseUpper && (prev == caseLower || prev == caseDigit):
		return splitBefore
	case cur == caseLower && prev == caseUpper && prev2 == caseUpper:
		return splitBeforePrev
	default:
		return noSplit
	}
}

// dedupTokens removes repeats while preserving first-occurrence order:
// repeating a word must not inflate a score (that would be a trivially
// gameable ranking signal).
func dedupTokens(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, t := range in {
		if seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return out
}
