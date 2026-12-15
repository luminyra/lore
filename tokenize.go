package lore

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxTermRunes is the longest term the tokenizer emits. Longer words are cut
// to their first MaxTermRunes runes, on both the indexing and the query side,
// so they still match each other.
const MaxTermRunes = 64

// Kind tells how a token was made.
type Kind uint8

const (
	// Word is a run of letters and digits outside the CJK scripts, folded to
	// lower case without diacritics and with English plurals reduced.
	Word Kind = iota + 1
	// Unigram is a single CJK character.
	Unigram
	// Bigram is two adjacent CJK characters.
	Bigram
)

// Token is one searchable term of a text.
type Token struct {
	// Term is the normalized form that is stored and matched.
	Term string
	// Start and End are the byte offsets of the source text the term covers.
	Start, End int
	// Pos is the term's position. Adjacent words have adjacent positions; in
	// a CJK run the unigram and the bigram that start at the same character
	// share its position.
	Pos  int
	Kind Kind
}

// Tokenize splits text into the terms lore indexes. It needs no dictionary:
//
//   - Letters and digits outside the CJK scripts form words. A word is folded
//     to lower case, Latin diacritics are removed ("Café" is "cafe"),
//     full-width forms become ASCII, an English possessive "'s" is dropped and
//     common English plurals are reduced ("queries" is "query", "boxes" is
//     "box"). Apostrophes inside a word are removed ("don't" is "dont").
//   - Han, Hiragana, Katakana and Hangul characters form CJK runs. Each run
//     yields every character (a unigram) and every pair of adjacent
//     characters (a bigram), so any substring of the run can be found.
//   - Everything else separates tokens.
//
// Tokens are ordered by Start; within a CJK run the unigram of a character
// precedes the bigram that starts there.
func Tokenize(text string) []Token {
	var out []Token
	analyze(text, func(t Token) { out = append(out, t) })
	return out
}

// Terms returns the distinct terms of text in first-seen order.
func Terms(text string) []string {
	seen := make(map[string]bool)
	var out []string
	analyze(text, func(t Token) {
		if !seen[t.Term] {
			seen[t.Term] = true
			out = append(out, t.Term)
		}
	})
	return out
}

type runeClass uint8

const (
	classSep runeClass = iota
	classWord
	classCJK
	classJoin // an apostrophe, kept only between two word runes
)

func classify(r rune) runeClass {
	switch {
	case r < 0x80:
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return classWord
		case r == '\'':
			return classJoin
		}
		return classSep
	case isCJK(r):
		return classCJK
	case r == '’' || r == 'ʼ':
		return classJoin
	case unicode.IsLetter(r), unicode.IsDigit(r), unicode.IsMark(r):
		return classWord
	}
	return classSep
}

func isCJK(r rune) bool {
	switch {
	case r == 0x30FB: // the Katakana middle dot separates words
		return false
	case r >= 0x3040 && r <= 0x30FF, // Hiragana, Katakana, the prolonged sound mark
		r >= 0x31F0 && r <= 0x31FF,                // Katakana phonetic extensions
		r >= 0xFF66 && r <= 0xFF9F,                // half-width Katakana
		r == 0x3005 || r == 0x3006 || r == 0x3007: // 々 〆 〇
		return true
	}
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hangul, r)
}

// normalize maps full-width ASCII to ASCII. It is applied to every rune
// before classification.
func normalize(r rune) rune {
	if r >= 0xFF01 && r <= 0xFF5E {
		return r - 0xFEE0
	}
	return r
}

func analyze(text string, emit func(Token)) {
	pos := 1
	i := 0
	for i < len(text) {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch classify(normalize(r)) {
		case classWord:
			end := scanWord(text, i)
			if term := wordTerm(text[i:end]); term != "" {
				emit(Token{Term: term, Start: i, End: end, Pos: pos, Kind: Word})
				pos++
			}
			i = end
		case classCJK:
			end := i
			var starts []int
			for end < len(text) {
				r, n := utf8.DecodeRuneInString(text[end:])
				if classify(normalize(r)) != classCJK {
					break
				}
				starts = append(starts, end)
				end += n
			}
			starts = append(starts, end)
			for k := 0; k+1 < len(starts); k++ {
				emit(Token{Term: cjkTerm(text[starts[k]:starts[k+1]]), Start: starts[k], End: starts[k+1], Pos: pos + k, Kind: Unigram})
				if k+2 < len(starts) {
					emit(Token{Term: cjkTerm(text[starts[k]:starts[k+2]]), Start: starts[k], End: starts[k+2], Pos: pos + k, Kind: Bigram})
				}
			}
			pos += len(starts) - 1
			i = end
		default:
			i += size
		}
	}
}

// scanWord returns the end of the word that starts at i. An apostrophe
// belongs to the word only between two word runes.
func scanWord(text string, i int) int {
	end := i
	for end < len(text) {
		r, n := utf8.DecodeRuneInString(text[end:])
		switch classify(normalize(r)) {
		case classWord:
			end += n
			continue
		case classJoin:
			if next, _ := utf8.DecodeRuneInString(text[end+n:]); end+n < len(text) && classify(normalize(next)) == classWord {
				end += n
				continue
			}
		}
		break
	}
	return end
}

func cjkTerm(s string) string {
	var b strings.Builder
	for _, r := range s {
		b.WriteRune(unicode.ToLower(normalize(r)))
	}
	return b.String()
}

func wordTerm(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	n := 0
	ascii := true
	possessive := strings.HasSuffix(raw, "'s") || strings.HasSuffix(raw, "'S") ||
		strings.HasSuffix(raw, "’s") || strings.HasSuffix(raw, "’S")
	if possessive {
		_, size := utf8.DecodeLastRuneInString(raw)
		raw = raw[:len(raw)-size]
		_, size = utf8.DecodeLastRuneInString(raw)
		raw = raw[:len(raw)-size]
	}
	for _, r := range raw {
		r = normalize(r)
		if classify(r) == classJoin {
			continue
		}
		if unicode.IsMark(r) && r >= 0x300 && r <= 0x36F {
			continue // a combining diacritic
		}
		if n == MaxTermRunes {
			break
		}
		for _, f := range fold(unicode.ToLower(r)) {
			if f >= utf8.RuneSelf {
				ascii = false
			}
			b.WriteRune(f)
		}
		n++
	}
	term := b.String()
	if ascii {
		term = plural(term)
	}
	return term
}

// plural reduces common English plurals: it is not a stemmer.
func plural(w string) string {
	if len(w) <= 3 || w[len(w)-1] != 's' || !isLetters(w) {
		return w
	}
	switch {
	case strings.HasSuffix(w, "ies") && len(w) > 4:
		return w[:len(w)-3] + "y"
	case strings.HasSuffix(w, "sses"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "xes"), strings.HasSuffix(w, "ches"), strings.HasSuffix(w, "shes"):
		return w[:len(w)-2]
	case strings.HasSuffix(w, "ss"), strings.HasSuffix(w, "us"), strings.HasSuffix(w, "is"):
		return w
	}
	return w[:len(w)-1]
}

func isLetters(w string) bool {
	for i := range len(w) {
		if w[i] < 'a' || w[i] > 'z' {
			return false
		}
	}
	return true
}

// fold removes the diacritics of precomposed Latin letters.
func fold(r rune) string {
	if r < 0xC0 || r > 0x17F {
		return string(r)
	}
	if s, ok := folds[r]; ok {
		return s
	}
	return string(r)
}

var folds = func() map[rune]string {
	m := make(map[rune]string)
	for base, letters := range map[string]string{
		"a": "àáâãäåāăą", "c": "çćĉċč", "d": "ďđ", "e": "èéêëēĕėęě",
		"g": "ĝğġģ", "h": "ĥħ", "i": "ìíîïĩīĭįı", "j": "ĵ", "k": "ķ",
		"l": "ĺļľŀł", "n": "ñńņňŉ", "o": "òóôõöøōŏő", "r": "ŕŗř",
		"s": "śŝşš", "t": "ţťŧ", "u": "ùúûüũūŭůűų", "w": "ŵ", "y": "ýÿŷ",
		"z": "źżž", "ae": "æ", "oe": "œ", "ss": "ß", "th": "þ", "dh": "ð",
	} {
		for _, r := range letters {
			m[r] = base
		}
	}
	return m
}()

// group is a phrase of query terms that must appear at consecutive
// positions: one word, one CJK character, or the bigrams of a CJK run.
type group []string

// MaxQueryTerms is how many terms of a query text lore uses. Later terms
// are ignored, so that a pasted paragraph cannot make a search expensive.
const MaxQueryTerms = 64

// queryGroups turns a query into its phrases. A CJK run of one character
// searches its unigram; a longer run searches its bigrams as a phrase, which
// matches exactly the texts that contain the run. It keeps the first
// MaxQueryTerms terms.
func queryGroups(q string) []group {
	var groups []group
	seen := make(map[string]bool)
	room := MaxQueryTerms
	var run []Token
	flush := func() {
		var g group
		switch len(run) {
		case 0:
			return
		case 1:
			g = group{run[0].Term}
		default:
			for _, t := range run {
				if t.Kind == Bigram {
					g = append(g, t.Term)
				}
			}
		}
		run = run[:0]
		if len(g) > room {
			g = g[:room]
		}
		if key := strings.Join(g, "\x00"); len(g) > 0 && !seen[key] {
			seen[key] = true
			groups = append(groups, g)
			room -= len(g)
		}
	}
	lastEnd := -1
	analyze(q, func(t Token) {
		if t.Kind == Word {
			flush()
			run = append(run, t)
			flush()
			return
		}
		if t.Kind == Unigram && t.Start != lastEnd {
			flush()
		}
		if t.Kind == Unigram {
			lastEnd = t.End
		}
		run = append(run, t)
	})
	flush()
	return groups
}
