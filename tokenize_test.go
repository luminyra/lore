package lore

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func terms(text string) string {
	var out []string
	for _, t := range Tokenize(text) {
		out = append(out, t.Term)
	}
	return strings.Join(out, " ")
}

func TestTokenize(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"Hello, World!", "hello world"},
		{"Queries, boxes, matches, classes, bus, this, cats, wishes, is", "query box match class bus this cat wish is"},
		{"Café naïve façade Zoë Straße Æsir Øre", "cafe naive facade zoe strasse aesir ore"},
		{"Café", "cafe"},
		{"don't John's JAMES’S it’s", "dont john jame it"},
		{"'quoted' rock'n'roll trailing' x'", "quoted rocknroll trailing x"},
		{"ＧＰＴ－４ｏ　模型", "gpt 4o 模 模型 型"},
		{"v1.2.3 user_id e-mail 3.14", "v1 2 3 user id e mail 3 14"},
		{"数据库", "数 数据 据 据库 库"},
		{"用Go写", "用 go 写"},
		{"東京タワーに行く", "東 東京 京 京タ タ タワ ワ ワー ー ーに に に行 行 行く く"},
		{"カタ・カナ", "カ カタ タ カ カナ ナ"},
		{"한국어 검색", "한 한국 국 국어 어 검 검색 색"},
		{"ｶﾀｶﾅ", "ｶ ｶﾀ ﾀ ﾀｶ ｶ ｶﾅ ﾅ"},
		{"人々〇", "人 人々 々 々〇 〇"},
		{"Привет мир Ελληνικά", "привет мир ελληνικά"},
		{"emoji 🙂 here", "emoji here"},
		{"ÀB", "ab"},
		{"ĳ", "ĳ"},
		{"Ab12Cd", "ab12cd"},
	} {
		if got := terms(tc.in); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTokenizeOffsetsAndPositions(t *testing.T) {
	text := "Go 数据库, ok"
	toks := Tokenize(text)
	want := []Token{
		{"go", 0, 2, 1, Word},
		{"数", 3, 6, 2, Unigram}, {"数据", 3, 9, 2, Bigram},
		{"据", 6, 9, 3, Unigram}, {"据库", 6, 12, 3, Bigram},
		{"库", 9, 12, 4, Unigram},
		{"ok", 14, 16, 5, Word},
	}
	if len(toks) != len(want) {
		t.Fatalf("%+v", toks)
	}
	for i := range want {
		if toks[i] != want[i] {
			t.Errorf("%d: got %+v, want %+v", i, toks[i], want[i])
		}
	}
}

func TestTokenizeLongWord(t *testing.T) {
	long := strings.Repeat("a", 100)
	toks := Tokenize(long + " b")
	if len(toks) != 2 || utf8.RuneCountInString(toks[0].Term) != MaxTermRunes || toks[0].End != 100 {
		t.Fatalf("%+v", toks)
	}
}

func TestTerms(t *testing.T) {
	if got := strings.Join(Terms("the cat and THE cats"), " "); got != "the cat and" {
		t.Fatal(got)
	}
}

func TestQueryGroups(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Go 数据库 猫 ok go", "go|数据 据库|猫|ok"},
		{"数据，数据库", "数据|数据 据库"},
		{"!!!", ""},
		{strings.Repeat("w ", 70), "w"},
	} {
		var parts []string
		for _, g := range queryGroups(tc.in) {
			parts = append(parts, strings.Join(g, " "))
		}
		if got := strings.Join(parts, "|"); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestQueryGroupsCap(t *testing.T) {
	var words []string
	for i := range 70 {
		words = append(words, "w"+strings.Repeat("x", i))
	}
	groups := queryGroups(strings.Join(words, " ") + " 数据库")
	if len(groups) != MaxQueryTerms {
		t.Fatal(len(groups))
	}
	groups = queryGroups(strings.Join(words[:63], " ") + " 数据库")
	if len(groups) != 64 || strings.Join(groups[63], " ") != "数据" {
		t.Fatal(groups[63])
	}
	if n := len(queryGroups(strings.Repeat("数", 500))[0]); n != MaxQueryTerms {
		t.Fatal(n)
	}
}

func FuzzTokenize(f *testing.F) {
	for _, s := range []string{"", "Hello world", "数据库迁移", "東京タワー", "don't", "ＡＢＣ", "\xff\xfe", "a'", "'s", "İstanbul"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		toks := Tokenize(s)
		last := -1
		for _, tok := range toks {
			if tok.Term == "" || tok.Start < 0 || tok.End > len(s) || tok.Start >= tok.End {
				t.Fatalf("bad token %+v in %q", tok, s)
			}
			if tok.Start < last || tok.Pos < 1 {
				t.Fatalf("out of order %+v in %q", tok, s)
			}
			last = tok.Start
			if utf8.RuneCountInString(tok.Term) > 2*MaxTermRunes {
				t.Fatalf("term too long %q", tok.Term)
			}
			// A token's own text produces the same term.
			if tok.Kind == Word {
				again := Tokenize(s[tok.Start:tok.End])
				if len(again) == 0 || again[0].Term != tok.Term {
					t.Fatalf("unstable term %q from %q: %+v", tok.Term, s[tok.Start:tok.End], again)
				}
			}
		}
		// Every query group of a text occurs in that text as a phrase.
		if utf8.ValidString(s) {
			sn := snippet(s, queryGroups(s), 1<<20)
			if len(queryGroups(s)) > 0 && len(sn.Highlights) == 0 {
				t.Fatalf("no highlight for %q", s)
			}
		}
		for _, c := range (Chunker{MaxRunes: 20, OverlapRunes: 5}).Split(s) {
			if c.Text != s[c.Start:c.End] || utf8.RuneCountInString(c.Text) > 20 {
				t.Fatalf("bad chunk %+v of %q", c, s)
			}
		}
	})
}
