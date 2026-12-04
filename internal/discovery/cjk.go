package discovery

import (
	"strings"
	"unicode"
)

// Scripts written without spaces between words — Han, Hiragana, Katakana,
// and Hangul — cannot be split into words by whitespace, and this package
// carries no dictionary to segment them. Before this file, tokenize kept a
// whole run of them as ONE token, so "帮我截个图" was looked for as a single
// word that no description contains, and a Chinese description such as
// "查询城市天气预报" was findable only by a query equal to that entire run.
//
// The replacement is dictionary-free and deterministic:
//
//   - tokenize splits wherever such a script meets another, so "截图screenshot"
//     is two tokens;
//   - a query run is cut at runes that say nothing about a tool (stopRunes:
//     我, 帮, 个, を, …) into pieces, each one a term, and Japanese okurigana
//     is dropped from them;
//   - the index holds every rune and every two-rune window (bigram) of a run;
//   - a piece matches a field when all its bigrams are there (exact), or at
//     least half of them, or — for a one-rune piece — the rune itself, or —
//     for Hangul hitting no bigram — its first syllable (all weak).
//
// A spaceless term counts toward coverage only for a tool whose text has such
// a script at all (toolIndex.spaceless): "截图 screenshot" is "screenshot" to a
// tool described in English, rather than a query the tool can at best half
// satisfy.

// isSpaceless reports a rune of a script written without spaces. U+30FC, the
// Katakana prolonged sound mark, is in the Common script, but splitting a
// katakana word at it ("スクリーン" → "スクリ", "ン") would break the word.
func isSpaceless(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) || r == 'ー'
}

// spacelessToken reports that a token produced by tokenize is a run of a
// spaceless script. tokenize never mixes the two classes in one token, so
// the first rune decides.
func spacelessToken(tok string) bool {
	for _, r := range tok {
		return isSpaceless(r)
	}
	return false
}

// stopRunes are function characters: pronouns, particles and measure words
// that appear in a request but never in what a tool does. The list is short
// on purpose — a rune that also begins real words (下 in 下载, 能 in 功能, 地 in
// 地址) is left off, because cutting a query there loses the word.
var stopRunes = map[rune]bool{
	// Chinese
	'我': true, '你': true, '您': true, '他': true, '她': true, '它': true, '们': true,
	'帮': true, '请': true, '把': true, '给': true, '的': true, '了': true,
	'吗': true, '呢': true, '吧': true, '啊': true, '呀': true, '个': true,
	'和': true, '与': true,
	// Japanese particles
	'を': true, 'は': true, 'が': true, 'に': true, 'で': true, 'の': true,
	'と': true, 'も': true, 'へ': true, 'や': true, 'か': true, 'ね': true, 'よ': true,
}

// spacelessPieces cuts one spaceless query token at its stop runes, and
// drops okurigana: a hiragana run following kanji or katakana is the
// inflected ending of the word before it, and a description writes the same
// verb in another form (撮って in a query, 撮る in a description share only
// 撮). "帮我截个图" → ["截", "图"]; "发送聊天消息" → ["发送聊天消息"];
// "スクリーンショットを撮って" → ["スクリーンショット", "撮"]. Hiragana that
// starts a piece is a word of its own and stays.
func spacelessPieces(tok string) []string {
	var out []string
	var b strings.Builder
	afterStem := false // the previous rune was kanji, katakana, or okurigana after one
	flush := func() {
		if b.Len() > 0 {
			out = append(out, b.String())
			b.Reset()
		}
	}
	for _, r := range tok {
		switch {
		case stopRunes[r]:
			flush()
			afterStem = false
		case unicode.Is(unicode.Hiragana, r) && afterStem:
			flush() // okurigana: dropped, and the piece ends here
		default:
			b.WriteRune(r)
			afterStem = unicode.In(r, unicode.Han, unicode.Katakana) || r == 'ー'
		}
	}
	flush()
	return out
}

// spacelessGrams returns at most budget index entries of one spaceless run,
// in source order: each rune, then the bigram it starts. Emitting in that
// order is what makes the bound cut the TAIL of a run: all unigrams first
// would let a long enough run spend the whole budget before its first bigram,
// and every query of two runes or more would miss even the run's opening
// words. Duplicates are left for the token set to collapse.
func spacelessGrams(tok string, budget int) []string {
	rs := []rune(tok)
	out := make([]string, 0, min(2*len(rs), budget))
	for i := 0; i < len(rs) && len(out) < budget; i++ {
		out = append(out, string(rs[i]))
		if i+1 < len(rs) && len(out) < budget {
			out = append(out, string(rs[i:i+2]))
		}
	}
	return out
}

// maxSpacelessGrams bounds what one field's spaceless runs add to the index,
// for the same reason MaxDescriptionTokens bounds the tokens: a run has no
// spaces to stop at, so a hostile server could otherwise ship one run of a
// hundred thousand runes and make every search walk its grams. Entries past
// the bound are not indexed.
const maxSpacelessGrams = 4 * MaxDescriptionTokens

// indexTokens expands a field's tokens for indexing: an ordinary token is
// kept, a spaceless run is replaced by its grams, and the grams of all runs
// together stop at maxSpacelessGrams — applied while they are generated, so
// a hostile run costs the bound and not its length. It reports whether any spaceless run
// was seen.
func indexTokens(tokens []string) (out []string, spaceless bool) {
	out = make([]string, 0, len(tokens))
	budget := maxSpacelessGrams
	for _, t := range tokens {
		if !spacelessToken(t) {
			out = append(out, t)
			continue
		}
		spaceless = true
		g := spacelessGrams(t, budget)
		budget -= len(g)
		out = append(out, g...)
	}
	return out, spaceless
}

// spacelessFieldScore scores one spaceless query piece against a field.
func spacelessFieldScore(ts tokenSet, piece string, weight int) int {
	rs := []rune(piece)
	if len(rs) == 1 {
		if ts.hasExact(piece) {
			return weight * prefixFactor
		}
		return 0
	}
	total, hit := len(rs)-1, 0
	for i := 0; i < total; i++ {
		if ts.hasExact(string(rs[i : i+2])) {
			hit++
		}
	}
	switch {
	case hit == total:
		return weight * exactFactor
	case 2*hit >= total:
		return weight * prefixFactor
	case hit == 0 && unicode.Is(unicode.Hangul, rs[0]) && ts.hasExact(string(rs[0])):
		// Korean writes a word's ending as further syllables (읽기, 읽습니다),
		// so two forms of one verb can share no bigram at all — only the
		// first syllable. Weak, and only for Hangul: a Chinese piece sharing
		// only its first character is usually a different word.
		return weight * prefixFactor
	default:
		return 0
	}
}
