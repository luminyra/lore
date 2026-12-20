package lore

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestDocumentValidate(t *testing.T) {
	ok := Document{Namespace: "n", ID: "i"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("x", MaxKeyBytes+1)
	bad := map[string]Document{
		"no namespace":  {ID: "i"},
		"star":          {Namespace: "a/*", ID: "i"},
		"no id":         {Namespace: "n"},
		"long id":       {Namespace: "n", ID: long},
		"long owner":    {Namespace: "n", ID: "i", Owner: long},
		"empty label":   {Namespace: "n", ID: "i", Access: []string{""}},
		"many labels":   {Namespace: "n", ID: "i", Access: make([]string, MaxLabels+1)},
		"nul":           {Namespace: "n", ID: "i\x00"},
		"utf8":          {Namespace: "n", ID: "i", Text: "\xff"},
		"long title":    {Namespace: "n", ID: "i", Title: strings.Repeat("x", MaxValueBytes+1)},
		"long text":     {Namespace: "n", ID: "i", Text: strings.Repeat("x", MaxTextBytes+1)},
		"field key":     {Namespace: "n", ID: "i", Fields: map[string]string{"": "v"}},
		"metadata nul":  {Namespace: "n", ID: "i", Metadata: map[string]string{"k": "\x00"}},
		"metadata long": {Namespace: "n", ID: "i", Metadata: map[string]string{"k": strings.Repeat("x", MaxValueBytes+1)}},
	}
	for name, d := range bad {
		if err := d.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := (Document{ID: "i"}).Validate(); !strings.HasPrefix(err.Error(), "lore: namespace is empty") {
		t.Fatal(err)
	}
}

func TestScopeValidate(t *testing.T) {
	for _, s := range []Scope{{}, {Namespace: "/*"}, {Namespace: "a*"}, {Namespace: "a/*/*"}, {Owner: strings.Repeat("x", 300)}} {
		if err := s.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", s, err)
		}
	}
	for _, s := range []Scope{{Namespace: "a"}, {Namespace: "a/*"}, {Owner: "o"}} {
		if err := s.Validate(); err != nil {
			t.Errorf("%+v: %v", s, err)
		}
	}
}

func TestQueryValidate(t *testing.T) {
	base := Query{Namespaces: []string{"n"}, Text: "x"}
	if err := base.Validate(); err != nil {
		t.Fatal(err)
	}
	mods := map[string]func(*Query){
		"no namespace":  func(q *Query) { q.Namespaces = nil },
		"bad pattern":   func(q *Query) { q.Namespaces = []string{"*"} },
		"owner":         func(q *Query) { q.Owner = "\x00" },
		"principal":     func(q *Query) { q.Principals = []string{"\xff"} },
		"metadata key":  func(q *Query) { q.Metadata = map[string]string{"": "v"} },
		"metadata val":  func(q *Query) { q.Metadata = map[string]string{"k": "\xff"} },
		"mode":          func(q *Query) { q.Mode = 9 },
		"match":         func(q *Query) { q.Match = 9 },
		"sort":          func(q *Query) { q.Sort = 9 },
		"limit":         func(q *Query) { q.Limit = MaxLimit + 1 },
		"negative":      func(q *Query) { q.Limit = -1 },
		"offset":        func(q *Query) { q.Offset = -1 },
		"deep offset":   func(q *Query) { q.Offset = MaxOffset + 1 },
		"newest vector": func(q *Query) { q.Sort, q.Mode = Newest, Vector },
		"empty":         func(q *Query) { q.Text = "  " },
		"long":          func(q *Query) { q.Text = strings.Repeat("x", MaxValueBytes+1) },
		"utf8":          func(q *Query) { q.Text = "\xff" },
	}
	deepest := base
	deepest.Offset = MaxOffset
	if err := deepest.Validate(); err != nil {
		t.Errorf("offset MaxOffset: %v", err)
	}
	for name, mod := range mods {
		q := base
		mod(&q)
		if err := q.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNewOptions(t *testing.T) {
	if _, err := New(Options{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := New(Options{Store: NewMemStore(), Candidates: -1}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	idx, err := New(Options{Store: NewMemStore()})
	if err != nil || idx.opts.EmbedBatch != 64 || idx.opts.SnippetRunes != 200 || idx.opts.Candidates != 100 || idx.opts.RRFK != 60 {
		t.Fatal(idx.opts, err)
	}
}

func TestIndexArgumentErrors(t *testing.T) {
	idx, _ := New(Options{Store: NewMemStore()})
	ctx := t.Context()
	if err := idx.Upsert(ctx, Document{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := idx.Delete(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := idx.Delete(ctx, "n", ""); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := idx.DeleteScope(ctx, Scope{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := idx.SetAccess(ctx, "n", "i", []string{""}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := idx.Get(ctx, "", "i", nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := idx.Get(ctx, "n", "", nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := idx.Search(ctx, Query{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	q := Query{Namespaces: []string{"n"}, Text: "x", Mode: Vector}
	if _, err := idx.Search(ctx, q); !errors.Is(err, ErrNoVectors) {
		t.Fatal(err)
	}
	q = Query{Namespaces: []string{"n"}, Vector: []float32{1}, Mode: Keyword}
	if _, err := idx.Search(ctx, q); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	q = Query{Namespaces: []string{"n"}, Vector: []float32{0, 0}}
	if _, err := idx.Search(ctx, q); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestEmbedErrors(t *testing.T) {
	ctx := t.Context()
	for name, e := range map[string]EmbedFunc{
		"error": func(context.Context, []string) ([][]float32, error) { return nil, errFake },
		"count": func(context.Context, []string) ([][]float32, error) { return nil, nil },
		"empty": func(_ context.Context, t []string) ([][]float32, error) { return [][]float32{{}}, nil },
		"zero":  func(_ context.Context, t []string) ([][]float32, error) { return [][]float32{{0, 0}}, nil },
		"nan": func(_ context.Context, t []string) ([][]float32, error) {
			return [][]float32{{float32(math.NaN())}}, nil
		},
		"dimension": func(_ context.Context, t []string) ([][]float32, error) { return [][]float32{{1, 2, 3}}, nil },
	} {
		idx, _ := New(Options{Store: NewMemStore(), Embedder: e, Dimensions: 2})
		err := idx.Upsert(ctx, Document{Namespace: "n", ID: "i", Text: "hello"})
		if !errors.Is(err, ErrEmbedding) {
			t.Errorf("%s: %v", name, err)
		}
		if name == "error" && !errors.Is(err, errFake) {
			t.Errorf("cause lost: %v", err)
		}
		if _, err := idx.Search(ctx, Query{Namespaces: []string{"n"}, Text: "hello"}); !errors.Is(err, ErrEmbedding) {
			t.Errorf("%s search: %v", name, err)
		}
	}
	// Mixed lengths within a batch fail without Dimensions too.
	mixed := EmbedFunc(func(context.Context, []string) ([][]float32, error) { return [][]float32{{1}, {1, 2}}, nil })
	if _, err := embed(ctx, mixed, []string{"a", "b"}, 10, 0); !errors.Is(err, ErrEmbedding) {
		t.Fatal(err)
	}
}

func TestEmbedBatches(t *testing.T) {
	e := &hashEmbedder{}
	idx, _ := New(Options{Store: NewMemStore(), Embedder: e, EmbedBatch: 2, Chunker: Chunker{MaxRunes: 10, OverlapRunes: -1}})
	err := idx.Upsert(t.Context(),
		Document{Namespace: "n", ID: "a", Access: []string{Public}, Title: "Only a title"},
		Document{Namespace: "n", ID: "b", Text: "One. Two. Three. Four. Five."})
	if err != nil || e.calls.Load() != 3 || e.texts.Load() != 5 {
		t.Fatal(err, e.calls.Load(), e.texts.Load())
	}
	hits, err := idx.Search(t.Context(), Query{Namespaces: []string{"n"}, Text: "title", Mode: Keyword})
	if err != nil || ids(hits) != "a" || hits[0].Text != "" {
		t.Fatal(hits, err)
	}
	if embedInput("", "x") != "x" || embedInput("t", "") != "t" || embedInput("t", "x") != "t\n\nx" {
		t.Fatal("embedInput")
	}
}

func TestEmbedderChangeReembeds(t *testing.T) {
	store := NewMemStore()
	ctx := t.Context()
	plain, _ := New(Options{Store: store})
	d := Document{Namespace: "n", ID: "a", Access: []string{Public}, Text: "hello world"}
	if err := plain.Upsert(ctx, d); err != nil {
		t.Fatal(err)
	}
	e := &hashEmbedder{}
	withVectors, _ := New(Options{Store: store, Embedder: e, EmbedderID: "v1"})
	if err := withVectors.Upsert(ctx, d); err != nil || e.texts.Load() != 1 {
		t.Fatal(err, e.texts.Load())
	}
	if err := withVectors.Upsert(ctx, d); err != nil || e.texts.Load() != 1 {
		t.Fatal(err, e.texts.Load())
	}
	v2, _ := New(Options{Store: store, Embedder: e, EmbedderID: "v2"})
	if err := v2.Upsert(ctx, d); err != nil || e.texts.Load() != 2 {
		t.Fatal(err, e.texts.Load())
	}
	hits, err := v2.Search(ctx, Query{Namespaces: []string{"n"}, Text: "hello", Mode: Vector})
	if err != nil || len(hits) != 1 {
		t.Fatal(hits, err)
	}
}

func TestSnippet(t *testing.T) {
	long := strings.Repeat("filler ", 30) + "the needle is here " + strings.Repeat("tail ", 60)
	for _, tc := range []struct {
		name, text, query string
		max               int
		want              string
	}{
		{"short", "a needle here", "needle", 200, "a [needle] here"},
		{"no match", strings.Repeat("ab ", 10), "zz", 10, "ab ab ab …"},
		{"centered", long, "needle", 40, "…iller the [needle] is here tail tail tai…"},
		{"at end", strings.Repeat("x ", 40) + "needle", "needle", 12, "… x x [needle]"},
		{"tiny", "abcdef", "abc", 1, "ab…"},
		{"phrase", "数据 库 数据库", "数据库", 200, "数据 库 [数据库]"},
		{"merge", "数据库数据库", "数据库", 200, "[数据库数据库]"},
		{"cut match", strings.Repeat("y", 50) + " needlessly needle", "needlessly needle", 20, "…yyyy [needlessly] ne…"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := snippet(tc.text, queryGroups(tc.query), tc.max)
			if got := marked(s); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if utf8.RuneCountInString(s.Text) > max(tc.max, 3) && utf8.RuneCountInString(tc.text) > max(tc.max, 3) {
				t.Fatalf("too long: %d", utf8.RuneCountInString(s.Text))
			}
		})
	}
	// A match cut off by the window is not highlighted.
	s := snippet(strings.Repeat("z", 30)+" abcdefghij", queryGroups("abcdefghij"), 10)
	if len(s.Highlights) != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestSnippetUTF16(t *testing.T) {
	s := Snippet{Text: "😀 数据 x", Highlights: []Span{{5, 11}, {12, 13}}}
	got := s.UTF16()
	if len(got) != 2 || got[0] != (Span{3, 5}) || got[1] != (Span{6, 7}) {
		t.Fatal(got)
	}
}

func TestSorting(t *testing.T) {
	at := func(ns, id string, score float64, created time.Time) candidate {
		return candidate{doc: Document{Namespace: ns, ID: id, CreatedAt: created}, score: score}
	}
	t0 := contractNow
	cs := []candidate{
		at("b", "1", 1, t0), at("a", "2", 1, t0), at("a", "1", 1, t0), at("a", "3", 1, t0.Add(time.Hour)), at("z", "z", 2, t0),
	}
	sortCandidates(cs)
	var got []string
	for _, c := range cs {
		got = append(got, c.doc.Namespace+c.doc.ID)
	}
	if strings.Join(got, ",") != "zz,a3,a1,a2,b1" {
		t.Fatal(got)
	}
	sortNewest(cs)
	got = got[:0]
	for _, c := range cs {
		got = append(got, c.doc.Namespace+c.doc.ID)
	}
	if strings.Join(got, ",") != "a3,a1,a2,b1,zz" {
		t.Fatal(got)
	}
	dup := []candidate{at("a", "1", 1, t0), at("a", "1", 1, t0)}
	dup[1].seq = 3
	if best := bestPerDocument(dup, 1); len(best) != 1 || best[0].seq != 0 {
		t.Fatal(best)
	}
}

func TestHybridOrdering(t *testing.T) {
	idx, _ := New(Options{Store: NewMemStore(), RRFK: 1})
	doc := func(id string, created time.Time) Document {
		return Document{Namespace: "n", ID: id, CreatedAt: created}
	}
	kw := []candidate{{doc: doc("a", contractNow)}, {doc: doc("b", contractNow)}}
	vec := []candidate{{doc: doc("b", contractNow), score: 0.9}, {doc: doc("c", contractNow.Add(time.Hour)), score: 0.5}, {doc: doc("d", contractNow), score: 0.4}}
	hits := idx.fuse(Hybrid, kw, vec)
	if ids(hits) != "b,a,c,d" || hits[0].KeywordRank != 2 || hits[0].VectorRank != 1 || hits[0].Similarity != 0.9 {
		t.Fatalf("%+v", hits)
	}
	// a (1/2) and c (1/3)... c ties with nobody; equal scores order newest first.
	tie := idx.fuse(Hybrid, []candidate{{doc: doc("old", contractNow)}}, []candidate{{doc: doc("new", contractNow.Add(time.Hour))}})
	if ids(tie) != "new,old" {
		t.Fatal(ids(tie))
	}
}

func TestMemStoreCanceled(t *testing.T) {
	s := NewMemStore()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	f := filter{}
	_, e1 := s.touch(ctx, Document{}, "", contractNow)
	_, e2 := s.remove(ctx, "n", nil)
	_, e3 := s.removeScope(ctx, Scope{Owner: "o"})
	_, e4 := s.get(ctx, "n", "i", f)
	_, e5 := s.keyword(ctx, f, keywordQuery{})
	_, e6 := s.nearest(ctx, f, nil, 1)
	_, e7 := s.purge(ctx, contractNow)
	for i, err := range []error{s.write(ctx, writeOp{}), e1, e2, e3, e4, e5, e6, e7, s.setAccess(ctx, "n", "i", nil, contractNow)} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%d: %v", i, err)
		}
	}
	if s.Len() != 0 {
		t.Fatal(s.Len())
	}
}

func TestMemory(t *testing.T) {
	now := contractNow
	idx, _ := New(Options{Store: NewMemStore(), Now: func() time.Time { return now }})
	if _, err := NewMemory(nil, MemoryOptions{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, o := range []MemoryOptions{
		{Principal: "p"},
		{Namespace: "m"},
		{Namespace: "m", Principal: "p", TTL: -1},
		{Namespace: "m", Principal: "p", Recency: 2},
	} {
		if _, err := NewMemory(idx, o); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", o, err)
		}
	}
	m, err := NewMemory(idx, MemoryOptions{Namespace: "m", Principal: "agent:1", Access: []string{"user:9"}, TTL: 24 * time.Hour, Recency: -1})
	if err != nil || m.opts.Recency != 0 || m.opts.HalfLife != 7*24*time.Hour {
		t.Fatal(m, err)
	}
	ctx := t.Context()
	if _, err := m.Remember(ctx, Memo{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	got, err := m.Remember(ctx, Memo{Text: "likes jazz", Metadata: map[string]string{"src": "chat"}}, Memo{ID: "fixed", Text: "likes jazz and blues"})
	if err != nil || len(got) != 2 || got[1] != "fixed" || len(got[0]) != 36 {
		t.Fatal(got, err)
	}
	rec, err := m.Recall(ctx, "jazz", 5)
	if err != nil || len(rec) != 2 || rec[0].Relevance != 1 || rec[0].Recency != 1 || rec[0].Score != rec[0].Relevance {
		t.Fatalf("%+v %v", rec, err)
	}
	// The human it is shared with can search it; others cannot.
	hits, _ := idx.Search(ctx, Query{Namespaces: []string{"m"}, Principals: []string{"user:9"}, Text: "blues"})
	if ids(hits) != "fixed" {
		t.Fatal(ids(hits))
	}
	if rec, _ := m.Recall(ctx, "", 1); len(rec) != 1 {
		t.Fatal(rec)
	}
	if _, err := m.Recall(ctx, "x", 0); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := m.Recall(ctx, "\xff", 1); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if n, err := m.Forget(ctx, "fixed"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	// TTL: the memory expires.
	now = now.Add(25 * time.Hour)
	if rec, _ := m.Recall(ctx, "jazz", 5); len(rec) != 0 {
		t.Fatal(rec)
	}
	if n, err := m.Clear(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if _, err := m.Remember(ctx, Memo{Text: "x", Metadata: map[string]string{"": ""}}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestMemoryRecency(t *testing.T) {
	now := contractNow
	idx, _ := New(Options{Store: NewMemStore(), Now: func() time.Time { return now }})
	m, _ := NewMemory(idx, MemoryOptions{Namespace: "m", Principal: "a", HalfLife: time.Hour, Recency: 0.9})
	_, err := m.Remember(t.Context(),
		Memo{ID: "strong-old", Text: "coffee coffee coffee order", At: now.Add(-10 * time.Hour)},
		Memo{ID: "weak-new", Text: "coffee and a long unrelated sentence about many other things", At: now})
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := m.Recall(t.Context(), "coffee", 1)
	if len(rec) != 1 || rec[0].ID != "weak-new" {
		t.Fatalf("%+v", rec)
	}
}
