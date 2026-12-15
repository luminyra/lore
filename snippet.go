package lore

import (
	"slices"
	"unicode/utf16"
	"unicode/utf8"
)

// Span is a half-open range [Start, End) of byte offsets.
type Span struct{ Start, End int }

// Snippet is an excerpt with highlighted matches.
type Snippet struct {
	// Text is the excerpt. A side that was cut off carries "…".
	Text string
	// Highlights are the byte ranges of Text that matched the query, sorted
	// and not overlapping. A match cut off by the excerpt is not
	// highlighted.
	Highlights []Span
}

// UTF16 returns the highlights as UTF-16 code unit offsets in Text, which is
// what JavaScript strings and many UI toolkits index by.
func (s Snippet) UTF16() []Span {
	out := make([]Span, len(s.Highlights))
	units := 0
	at := make(map[int]int, 2*len(s.Highlights))
	for i, r := range s.Text {
		at[i] = units
		units += utf16.RuneLen(r)
	}
	at[len(s.Text)] = units
	for i, h := range s.Highlights {
		out[i] = Span{at[h.Start], at[h.End]}
	}
	return out
}

const ellipsis = "…"

// matches returns the merged byte ranges of text where a query group
// occurs as a phrase.
func matches(text string, groups []group) []Span {
	if len(groups) == 0 {
		return nil
	}
	type key struct {
		pos  int
		term string
	}
	tokens := Tokenize(text)
	byPos := make(map[key]Token, len(tokens))
	for _, t := range tokens {
		byPos[key{t.Pos, t.Term}] = t
	}
	var spans []Span
	for _, t := range tokens {
		for _, g := range groups {
			if g[0] != t.Term {
				continue
			}
			end, ok := t.End, true
			for k := 1; k < len(g) && ok; k++ {
				var next Token
				next, ok = byPos[key{t.Pos + k, g[k]}]
				end = next.End
			}
			if ok {
				spans = append(spans, Span{t.Start, end})
			}
		}
	}
	slices.SortFunc(spans, func(a, b Span) int { return a.Start - b.Start })
	var merged []Span
	for _, s := range spans {
		if n := len(merged); n > 0 && s.Start <= merged[n-1].End {
			merged[n-1].End = max(merged[n-1].End, s.End)
			continue
		}
		merged = append(merged, s)
	}
	return merged
}

// snippet cuts an excerpt of at most maxRunes runes, counting the
// ellipses, that starts a little before the first match.
func snippet(text string, groups []group, maxRunes int) Snippet {
	maxRunes = max(maxRunes, 3)
	spans := matches(text, groups)
	starts := make([]int, 0, len(text)+1)
	for i := range text {
		starts = append(starts, i)
	}
	n := len(starts)
	starts = append(starts, len(text))
	if n <= maxRunes {
		return Snippet{Text: text, Highlights: spans}
	}
	first := 0
	if len(spans) > 0 {
		first = utf8.RuneCountInString(text[:spans[0].Start])
	}
	lead := min(40, maxRunes/4)
	a := max(0, first-lead)
	left := 0
	if a > 0 {
		left = 1
	}
	b := a + maxRunes - left - 1
	right := 1
	if b >= n {
		b, right = n, 0
		a, left = n-(maxRunes-1), 1
	}
	from, to := starts[a], starts[b]
	s := Snippet{Text: text[from:to]}
	shift := -from
	if left == 1 {
		s.Text = ellipsis + s.Text
		shift += len(ellipsis)
	}
	if right == 1 {
		s.Text += ellipsis
	}
	for _, sp := range spans {
		if sp.Start >= from && sp.End <= to {
			s.Highlights = append(s.Highlights, Span{sp.Start + shift, sp.End + shift})
		}
	}
	return s
}
