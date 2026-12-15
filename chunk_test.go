package lore

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func chunkTexts(c Chunker, text string) []string {
	var out []string
	for _, ch := range c.Split(text) {
		if ch.Text != text[ch.Start:ch.End] {
			panic("chunk text does not match offsets")
		}
		out = append(out, ch.Text)
	}
	return out
}

func TestChunkerSplit(t *testing.T) {
	for _, tc := range []struct {
		name string
		c    Chunker
		in   string
		want []string
	}{
		{"empty", Chunker{}, "", nil},
		{"blank", Chunker{}, " \n\t\n ", nil},
		{"short", Chunker{}, "  One sentence.  ", []string{"One sentence."}},
		{"sentences", Chunker{MaxRunes: 25, OverlapRunes: -1}, "One two three. Four five six! Seven eight? Nine.",
			[]string{"One two three.", "Four five six!", "Seven eight? Nine."}},
		{"decimal", Chunker{MaxRunes: 12, OverlapRunes: -1}, "Pi is 3.14. Yes.", []string{"Pi is 3.14.", "Yes."}},
		{"quotes", Chunker{MaxRunes: 14, OverlapRunes: -1}, `He said "Hi." Then left.`, []string{`He said "Hi."`, "Then left."}},
		{"cjk", Chunker{MaxRunes: 8, OverlapRunes: -1}, "第一句话。第二句话！！第三句？「引用。」完",
			[]string{"第一句话。", "第二句话！！", "第三句？", "「引用。」完"}},
		{"paragraphs", Chunker{MaxRunes: 30, OverlapRunes: -1}, "Para one is here.\n\n  \nPara two.\nSame para.",
			[]string{"Para one is here.", "Para two.\nSame para."}},
		{"long word", Chunker{MaxRunes: 5, OverlapRunes: -1}, "abcdefghijkl", []string{"abcde", "fghij", "kl"}},
		{"long sentence", Chunker{MaxRunes: 12, OverlapRunes: -1}, "aaaa bbbb cccc dddd eeee",
			[]string{"aaaa bbbb", "cccc dddd", "eeee"}},
		{"overlap", Chunker{MaxRunes: 20, OverlapRunes: 8}, "One. Two. Three. Four. Five. Six.",
			[]string{"One. Two. Three.", "Three. Four. Five.", "Five. Six."}},
		{"overlap limit", Chunker{MaxRunes: 12, OverlapRunes: 100}, "Aaaa. Bbbb. Cccc.",
			[]string{"Aaaa. Bbbb.", "Bbbb. Cccc."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := chunkTexts(tc.c, tc.in)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestChunkerLimits(t *testing.T) {
	for _, tc := range []struct {
		c                 Chunker
		maxRunes, overlap int
	}{
		{Chunker{}, 800, 100},
		{Chunker{MaxRunes: 50}, 50, 25},
		{Chunker{MaxRunes: -1, OverlapRunes: -5}, 800, 0},
		{Chunker{MaxRunes: 100, OverlapRunes: 10}, 100, 10},
	} {
		if m, o := tc.c.limits(); m != tc.maxRunes || o != tc.overlap {
			t.Errorf("%+v: %d %d", tc.c, m, o)
		}
	}
}

func TestChunkerBounds(t *testing.T) {
	var b strings.Builder
	for i := range 300 {
		b.WriteString([]string{"短句。", "A medium sentence here. ", "\n\n", "verylongwordwithoutanyspaces", "！", " "}[i%6])
	}
	text := b.String()
	c := Chunker{MaxRunes: 60, OverlapRunes: 15}
	chunks := c.Split(text)
	end := 0
	for i, ch := range chunks {
		if n := utf8.RuneCountInString(ch.Text); n > 60 || n == 0 {
			t.Fatalf("chunk %d has %d runes", i, n)
		}
		if strings.TrimSpace(ch.Text) != ch.Text {
			t.Fatalf("chunk %d not trimmed: %q", i, ch.Text)
		}
		if ch.Start > end {
			// Only white space may be skipped between chunks.
			if strings.TrimSpace(text[end:ch.Start]) != "" {
				t.Fatalf("gap before chunk %d: %q", i, text[end:ch.Start])
			}
		}
		end = max(end, ch.End)
	}
	if strings.TrimSpace(text[end:]) != "" {
		t.Fatal("text lost at the end")
	}
}
