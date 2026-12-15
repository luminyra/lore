package lore

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Chunker splits long texts into passages that are indexed, embedded and
// returned separately. The zero value uses the defaults.
type Chunker struct {
	// MaxRunes is the longest chunk in runes, 800 by default. A chunk ends at
	// a paragraph or sentence boundary when one fits; a longer sentence is cut
	// at a space, or between characters in CJK text.
	MaxRunes int
	// OverlapRunes is how much text, in whole sentences, a chunk repeats from
	// the end of the one before it, 100 runes by default. Negative turns
	// overlap off.
	OverlapRunes int
}

// Chunk is a passage of a text.
type Chunk struct {
	// Start and End are byte offsets in the source text.
	Start, End int
	// Text is the source text between Start and End.
	Text string
}

const (
	defaultMaxRunes     = 800
	defaultOverlapRunes = 100
)

func (c Chunker) limits() (maxRunes, overlap int) {
	maxRunes, overlap = c.MaxRunes, c.OverlapRunes
	if maxRunes <= 0 {
		maxRunes = defaultMaxRunes
	}
	switch {
	case overlap == 0:
		overlap = defaultOverlapRunes
	case overlap < 0:
		overlap = 0
	}
	if overlap > maxRunes/2 {
		overlap = maxRunes / 2
	}
	return maxRunes, overlap
}

// segment is a sentence, or a piece of one that did not fit in a chunk.
type segment struct {
	start, end int
	paragraph  bool // the first segment of a paragraph
}

// Split returns the chunks of text. Text with nothing but white space has no
// chunks. Chunks do not begin or end with white space.
func (c Chunker) Split(text string) []Chunk {
	maxRunes, overlap := c.limits()
	segs := c.segments(text, maxRunes)
	// span counts the runes of segments a through b, with the text between.
	span := func(a, b int) int { return utf8.RuneCountInString(text[segs[a].start:segs[b].end]) }
	var chunks []Chunk
	first := 0 // the current chunk starts at segs[first]
	emit := func(last int) {
		start, end := segs[first].start, segs[last].end
		chunks = append(chunks, Chunk{Start: start, End: end, Text: text[start:end]})
	}
	for i := 1; i < len(segs); i++ {
		full := span(first, i) > maxRunes
		// Prefer to end a chunk at a paragraph once it is half full.
		early := segs[i].paragraph && span(first, i-1) >= maxRunes/2
		if !full && !early {
			continue
		}
		emit(i - 1)
		next := i
		for next > first+1 && span(next-1, i-1) <= overlap && span(next-1, i) <= maxRunes {
			next--
		}
		first = next
	}
	if len(segs) > 0 {
		emit(len(segs) - 1)
	}
	return chunks
}

// segments splits text into trimmed sentences of at most maxRunes runes.
func (c Chunker) segments(text string, maxRunes int) []segment {
	var segs []segment
	paragraph := true
	add := func(start, end int) {
		start, end = trimSpace(text, start, end)
		if start == end {
			return
		}
		for _, piece := range cut(text, start, end, maxRunes) {
			segs = append(segs, segment{piece[0], piece[1], paragraph})
			paragraph = false
		}
	}
	start := 0
	for i := 0; i < len(text); {
		r, n := utf8.DecodeRuneInString(text[i:])
		next := i + n
		switch {
		case r == '\n':
			add(start, next)
			start = next
			if blank, after := blankLine(text, next); blank {
				paragraph = true
				next = after
				start = after
			}
		case strings.ContainsRune("。！？；…", r):
			for next < len(text) {
				r, n := utf8.DecodeRuneInString(text[next:])
				if !strings.ContainsRune("。！？；….!?", r) {
					break
				}
				next += n
			}
			next = closing(text, next)
			add(start, next)
			start = next
		case strings.ContainsRune(".!?;", r):
			end := closing(text, next)
			if end == len(text) || isSpaceAt(text, end) {
				add(start, end)
				start = end
				next = end
			}
		}
		i = next
	}
	add(start, len(text))
	return segs
}

// closing skips closing quotes and brackets after a sentence end.
func closing(text string, i int) int {
	for i < len(text) {
		r, n := utf8.DecodeRuneInString(text[i:])
		if !strings.ContainsRune("\"')]」』）”’", r) {
			break
		}
		i += n
	}
	return i
}

func isSpaceAt(text string, i int) bool {
	r, _ := utf8.DecodeRuneInString(text[i:])
	return unicode.IsSpace(r)
}

// blankLine reports whether the line starting at i holds only white space,
// and where the white space after it ends.
func blankLine(text string, i int) (bool, int) {
	blank := false
	for j := i; j < len(text); {
		r, n := utf8.DecodeRuneInString(text[j:])
		if !unicode.IsSpace(r) {
			if blank {
				return true, j
			}
			return false, i
		}
		if r == '\n' {
			blank = true
		}
		j += n
	}
	return blank, len(text)
}

// cut splits text[start:end] into pieces of at most maxRunes runes, at the
// last space of each piece when there is one in its second half.
func cut(text string, start, end, maxRunes int) [][2]int {
	var out [][2]int
	for start < end {
		i, count, space := start, 0, -1
		for i < end && count < maxRunes {
			r, n := utf8.DecodeRuneInString(text[i:])
			if unicode.IsSpace(r) && count >= maxRunes/2 {
				space = i
			}
			i += n
			count++
		}
		if i < end && space > start {
			i = space
		}
		a, b := trimSpace(text, start, i)
		out = append(out, [2]int{a, b})
		start, _ = trimSpace(text, i, end)
	}
	return out
}

// trimSpace narrows text[start:end] to exclude leading and trailing white
// space.
func trimSpace(text string, start, end int) (int, int) {
	for start < end {
		r, n := utf8.DecodeRuneInString(text[start:])
		if !unicode.IsSpace(r) {
			break
		}
		start += n
	}
	for end > start {
		r, n := utf8.DecodeLastRuneInString(text[:end])
		if !unicode.IsSpace(r) {
			break
		}
		end -= n
	}
	return start, end
}
