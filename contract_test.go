package lore

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// storeFactory returns a fresh, empty store for one test.
type storeFactory func(t *testing.T) Store

var contractNow = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// hashEmbedder maps each term to one of 128 dimensions, so texts that share
// terms are similar. It counts its calls.
type hashEmbedder struct{ calls, texts atomic.Int64 }

func (e *hashEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	e.calls.Add(1)
	e.texts.Add(int64(len(texts)))
	out := make([][]float32, len(texts))
	for i, text := range texts {
		v := make([]float32, 128)
		for _, term := range Terms(text) {
			h := fnv.New32a()
			h.Write([]byte(term))
			v[h.Sum32()%127]++
		}
		v[127] = 0.01
		out[i] = v
	}
	return out, nil
}

type fixture struct {
	t     *testing.T
	idx   *Index
	emb   *hashEmbedder
	now   *time.Time
	store Store
}

func newFixture(t *testing.T, newStore storeFactory, withEmbedder bool) *fixture {
	t.Helper()
	now := contractNow
	f := &fixture{t: t, now: &now, store: newStore(t)}
	opts := Options{Store: f.store, Now: func() time.Time { return *f.now }, Chunker: Chunker{MaxRunes: 120, OverlapRunes: 20}}
	if withEmbedder {
		f.emb = &hashEmbedder{}
		opts.Embedder, opts.EmbedderID = f.emb, "hash"
	}
	idx, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	f.idx = idx
	return f
}

func (f *fixture) upsert(docs ...Document) {
	f.t.Helper()
	if err := f.idx.Upsert(f.t.Context(), docs...); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) search(q Query) []Hit {
	f.t.Helper()
	if q.Namespaces == nil {
		q.Namespaces = []string{"acme/chat"}
	}
	hits, err := f.idx.Search(f.t.Context(), q)
	if err != nil {
		f.t.Fatal(err)
	}
	return hits
}

func ids(hits []Hit) string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Document.ID
	}
	return strings.Join(out, ",")
}

func sortedIDs(hits []Hit) string {
	out := strings.Split(ids(hits), ",")
	slices.Sort(out)
	return strings.Join(out, ",")
}

func marked(s Snippet) string {
	var b strings.Builder
	last := 0
	for _, h := range s.Highlights {
		b.WriteString(s.Text[last:h.Start] + "[" + s.Text[h.Start:h.End] + "]")
		last = h.End
	}
	return b.String() + s.Text[last:]
}

func chatDocs() []Document {
	return []Document{
		{Namespace: "acme/chat", ID: "en", Owner: "user:ann", Access: []string{"group:eng"},
			Text: "The database migrations finished before lunch.", CreatedAt: contractNow.Add(-3 * time.Hour)},
		{Namespace: "acme/chat", ID: "zh", Owner: "user:bob", Access: []string{"group:eng"},
			Text: "数据库迁移已经完成，大家可以继续工作。", CreatedAt: contractNow.Add(-2 * time.Hour)},
		{Namespace: "acme/chat", ID: "ja", Owner: "user:bob", Access: []string{"group:eng"},
			Text: "データベースの移行が東京で完了しました。", CreatedAt: contractNow.Add(-1 * time.Hour)},
		{Namespace: "acme/chat", ID: "mix", Owner: "user:cat", Access: []string{"group:ops"},
			Text: "Ops 说 database 迁移 OK 了", CreatedAt: contractNow.Add(-30 * time.Minute)},
		{Namespace: "acme/chat", ID: "secret", Owner: "user:dan",
			Text: "Dan's private database password is hunter2.", CreatedAt: contractNow.Add(-10 * time.Minute)},
		{Namespace: "acme/docs", ID: "handbook", Access: []string{Public}, Title: "Database handbook",
			Text: "How we run the database.", CreatedAt: contractNow.Add(-24 * time.Hour)},
		{Namespace: "other/chat", ID: "x", Access: []string{Public},
			Text: "database elsewhere", CreatedAt: contractNow.Add(-5 * time.Hour)},
	}
}

var eng = []string{"user:ann", "group:eng"}

func runContract(t *testing.T, newStore storeFactory) {
	t.Run("keyword languages", func(t *testing.T) {
		f := newFixture(t, newStore, false)
		f.upsert(chatDocs()...)
		all := []string{"user:ann", "group:eng", "group:ops"}
		for _, tc := range []struct{ text, want string }{
			{"database", "en,mix"},
			{"DATABASE migration", "en"},
			{"数据库", "zh"},
			{"数据 迁移", "zh"},
			{"据库迁", "zh"},
			{"库数", ""},
			{"データベース", "ja"},
			{"東京", "ja"},
			{"迁移", "mix,zh"},
			{"database 迁移", "mix"},
			{"!!!", ""},
		} {
			got := sortedIDs(f.search(Query{Principals: all, Text: tc.text}))
			if got != tc.want && !(got == "" && tc.want == "") {
				t.Errorf("%q: got %q, want %q", tc.text, got, tc.want)
			}
		}
		if got := sortedIDs(f.search(Query{Principals: all, Text: "lunch 東京", Match: Any})); got != "en,ja" {
			t.Errorf("any: %q", got)
		}
	})

	t.Run("snippets", func(t *testing.T) {
		f := newFixture(t, newStore, false)
		f.upsert(chatDocs()...)
		hits := f.search(Query{Principals: eng, Text: "migration database"})
		if len(hits) != 1 || marked(hits[0].Snippet) != "The [database] [migrations] finished before lunch." {
			t.Fatalf("%+v", hits)
		}
		hits = f.search(Query{Principals: eng, Text: "迁移"})
		if len(hits) != 1 || marked(hits[0].Snippet) != "数据库[迁移]已经完成，大家可以继续工作。" {
			t.Fatalf("%+v", hits)
		}
		if u := hits[0].Snippet.UTF16(); u[0] != (Span{3, 5}) {
			t.Fatalf("utf16 %v", u)
		}
	})

	t.Run("access control", func(t *testing.T) {
		f := newFixture(t, newStore, true)
		f.upsert(chatDocs()...)
		ctx := t.Context()
		q := Query{Text: "database"}
		cases := []struct {
			who  []string
			want string
		}{
			{nil, ""},
			{[]string{"user:zed"}, ""},
			{[]string{"group:ops"}, "mix"},
			{[]string{"user:dan"}, "secret"},
			{[]string{"user:cat"}, "mix"},
			{[]string{""}, ""},
		}
		for _, mode := range []Mode{Keyword, Vector, Hybrid} {
			for _, c := range cases {
				q.Principals, q.Mode = c.who, mode
				if got := sortedIDs(f.search(q)); got != c.want && !(got == "" && c.want == "") {
					t.Errorf("mode %d %v: got %q, want %q", mode, c.who, got, c.want)
				}
			}
		}
		// Public documents are visible to callers without principals.
		if got := ids(f.search(Query{Namespaces: []string{"acme/docs"}, Text: "database"})); got != "handbook" {
			t.Errorf("public: %q", got)
		}

		// Unshare with SetAccess: no hit, no snippet, no Get, in every mode.
		ann := Query{Principals: eng, Text: "migrations", Mode: Keyword}
		if got := ids(f.search(ann)); got != "en" {
			t.Fatalf("before revoke: %q", got)
		}
		if err := f.idx.SetAccess(ctx, "acme/chat", "en", []string{"group:ops"}); err != nil {
			t.Fatal(err)
		}
		bob := []string{"user:bob", "group:eng"}
		for _, mode := range []Mode{Keyword, Vector, Hybrid} {
			hits := f.search(Query{Principals: bob, Text: "database migrations lunch", Mode: mode, Match: Any})
			for _, h := range hits {
				if h.Document.ID == "en" || strings.Contains(h.Text, "lunch") || strings.Contains(h.Snippet.Text, "lunch") {
					t.Fatalf("mode %d leaked revoked document: %+v", mode, h)
				}
			}
		}
		if _, err := f.idx.Get(ctx, "acme/chat", "en", bob); !errors.Is(err, ErrNotFound) {
			t.Fatalf("get after revoke: %v", err)
		}
		// The owner keeps access.
		if got := ids(f.search(Query{Principals: []string{"user:ann"}, Text: "migrations", Mode: Keyword})); got != "en" {
			t.Fatalf("owner: %q", got)
		}

		// Unshare by upserting new labels: the text is not embedded again.
		before := f.emb.texts.Load()
		d := chatDocs()[1]
		d.Access = nil
		f.upsert(d)
		if f.emb.texts.Load() != before {
			t.Fatal("access change re-embedded the document")
		}
		for _, mode := range []Mode{Keyword, Vector, Hybrid} {
			if got := ids(f.search(Query{Principals: []string{"user:ann", "group:eng"}, Text: "数据库", Mode: mode})); strings.Contains(got, "zh") {
				t.Fatalf("mode %d: zh still visible: %q", mode, got)
			}
		}
		if _, err := f.idx.Get(ctx, "acme/chat", "zh", eng); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		got, err := f.idx.Get(ctx, "acme/chat", "zh", []string{"user:bob"})
		if err != nil || got.Text != d.Text || len(got.Access) != 0 {
			t.Fatalf("%+v %v", got, err)
		}
		if err := f.idx.SetAccess(ctx, "acme/chat", "missing", nil); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
	})

	t.Run("namespaces and scopes", func(t *testing.T) {
		f := newFixture(t, newStore, false)
		f.upsert(chatDocs()...)
		pub := []string{"group:eng", "group:ops"}
		if got := sortedIDs(f.search(Query{Namespaces: []string{"acme/*"}, Principals: pub, Text: "database"})); got != "en,handbook,mix" {
			t.Fatalf("prefix: %q", got)
		}
		if got := sortedIDs(f.search(Query{Namespaces: []string{"acme/docs", "other/chat"}, Text: "database"})); got != "handbook,x" {
			t.Fatalf("list: %q", got)
		}
		ctx := t.Context()
		if n, err := f.idx.Delete(ctx, "acme/chat", "en", "en", "nope"); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if n, err := f.idx.DeleteScope(ctx, Scope{Namespace: "acme/chat", Owner: "user:bob"}); err != nil || n != 2 {
			t.Fatal(n, err)
		}
		if n, err := f.idx.DeleteScope(ctx, Scope{Owner: "user:cat"}); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if n, err := f.idx.DeleteScope(ctx, Scope{Namespace: "acme/*"}); err != nil || n != 2 {
			t.Fatal(n, err)
		}
		if got := ids(f.search(Query{Namespaces: []string{"acme/*", "other/chat"}, Text: "database"})); got != "x" {
			t.Fatalf("after deletes: %q", got)
		}
		if n, err := f.idx.Delete(ctx, "acme/chat"); err != nil || n != 0 {
			t.Fatal(n, err)
		}
	})

	t.Run("namespace prefixes are literal", func(t *testing.T) {
		f := newFixture(t, newStore, true)
		for _, ns := range []string{"a_b/x", "acb/x", "a%b/x", "acccb/x", `a\b/x`, `a\\b/x`, "A_B/x"} {
			f.upsert(Document{Namespace: ns, ID: ns, Access: []string{Public}, Text: "database"})
		}
		for _, tc := range []struct {
			patterns []string
			want     string
		}{
			{[]string{"a_b/*"}, "a_b/x"},
			{[]string{"a%b/*"}, "a%b/x"},
			{[]string{`a\b/*`}, `a\b/x`},
			{[]string{`a\\b/*`}, `a\\b/x`},
			{[]string{"a_b/*", "a%b/*", "acb/x"}, "a%b/x,a_b/x,acb/x"},
		} {
			for _, mode := range []Mode{Keyword, Vector} {
				if got := sortedIDs(f.search(Query{Namespaces: tc.patterns, Text: "database", Mode: mode})); got != tc.want {
					t.Errorf("mode %d %q: got %q, want %q", mode, tc.patterns, got, tc.want)
				}
			}
		}
	})

	t.Run("filters order and paging", func(t *testing.T) {
		f := newFixture(t, newStore, false)
		f.upsert(chatDocs()...)
		f.upsert(Document{Namespace: "acme/chat", ID: "tagged", Owner: "user:ann", Text: "database tagged",
			Metadata: map[string]string{"kind": "note", "lang": "en"}, CreatedAt: contractNow.Add(-4 * time.Hour)})
		who := []string{"user:ann", "user:dan", "group:eng", "group:ops"}
		if got := ids(f.search(Query{Principals: who, Text: "database", Sort: Newest})); got != "secret,mix,en,tagged" {
			t.Fatalf("newest: %q", got)
		}
		if got := ids(f.search(Query{Principals: who, Text: "database", Sort: Newest, Limit: 2, Offset: 1})); got != "mix,en" {
			t.Fatalf("page: %q", got)
		}
		if got := ids(f.search(Query{Principals: who, Text: "database", Offset: 10})); got != "" {
			t.Fatalf("past end: %q", got)
		}
		if got := ids(f.search(Query{Principals: who, Sort: Newest, Limit: 3})); got != "secret,mix,ja" {
			t.Fatalf("browse: %q", got)
		}
		if got := ids(f.search(Query{Principals: who, Text: "database", Owner: "user:ann", Sort: Newest})); got != "en,tagged" {
			t.Fatalf("owner: %q", got)
		}
		if got := ids(f.search(Query{Principals: who, Text: "database", Metadata: map[string]string{"kind": "note"}})); got != "tagged" {
			t.Fatalf("metadata: %q", got)
		}
		if got := ids(f.search(Query{Principals: who, Text: "database", Metadata: map[string]string{"kind": "other"}})); got != "" {
			t.Fatalf("metadata miss: %q", got)
		}
		if got := ids(f.search(Query{Principals: who, Text: "database", Sort: Newest,
			After: contractNow.Add(-3 * time.Hour), Before: contractNow.Add(-10 * time.Minute)})); got != "mix,en" {
			t.Fatalf("range: %q", got)
		}
	})

	t.Run("expiry", func(t *testing.T) {
		f := newFixture(t, newStore, false)
		f.upsert(Document{Namespace: "acme/chat", ID: "tmp", Access: []string{Public}, Text: "ephemeral token",
			ExpiresAt: contractNow.Add(time.Hour)},
			Document{Namespace: "acme/chat", ID: "keep", Access: []string{Public}, Text: "durable token"})
		if got := sortedIDs(f.search(Query{Text: "token"})); got != "keep,tmp" {
			t.Fatalf("%q", got)
		}
		*f.now = contractNow.Add(time.Hour)
		if got := ids(f.search(Query{Text: "token"})); got != "keep" {
			t.Fatalf("expired visible: %q", got)
		}
		if _, err := f.idx.Get(t.Context(), "acme/chat", "tmp", nil); !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		if n, err := f.idx.Purge(t.Context()); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	})

	t.Run("documents round trip", func(t *testing.T) {
		f := newFixture(t, newStore, false)
		d := Document{Namespace: "acme/chat", ID: "d", Owner: "user:ann", Access: []string{"b", "a", "a"},
			Title: "Quarterly report", Text: "It's \"quoted\" and back\\slashed {braces}, commas.",
			Fields: map[string]string{"author": "Zoë"}, Metadata: map[string]string{"k": "v"},
			ExpiresAt: contractNow.Add(48 * time.Hour)}
		f.upsert(d)
		got, err := f.idx.Get(t.Context(), "acme/chat", "d", []string{"a"})
		if err != nil {
			t.Fatal(err)
		}
		if got.Text != d.Text || got.Title != d.Title || got.Owner != d.Owner || !slices.Equal(got.Access, []string{"a", "b"}) ||
			got.Fields["author"] != "Zoë" || got.Metadata["k"] != "v" || !got.CreatedAt.Equal(contractNow) ||
			!got.UpdatedAt.Equal(contractNow) || !got.ExpiresAt.Equal(d.ExpiresAt) {
			t.Fatalf("%+v", got)
		}
		for _, text := range []string{"quarterly", "zoe", "braces slashed"} {
			if hits := f.search(Query{Principals: []string{"a"}, Text: text}); len(hits) != 1 {
				t.Errorf("%q: %v", text, ids(hits))
			}
		}
		// A title hit ranks above a body hit.
		f.upsert(Document{Namespace: "acme/chat", ID: "body", Access: []string{"a"}, Text: "the quarterly numbers"})
		if got := ids(f.search(Query{Principals: []string{"a"}, Text: "quarterly"})); got != "d,body" {
			t.Errorf("title weight: %q", got)
		}
		// Updating without CreatedAt keeps it; with it, replaces it.
		*f.now = contractNow.Add(time.Hour)
		d.Text = "changed text"
		f.upsert(d)
		got, _ = f.idx.Get(t.Context(), "acme/chat", "d", []string{"a"})
		if !got.CreatedAt.Equal(contractNow) || !got.UpdatedAt.Equal(*f.now) || got.Text != "changed text" {
			t.Fatalf("%+v", got)
		}
		d.CreatedAt = contractNow.Add(-time.Hour)
		f.upsert(d)
		got, _ = f.idx.Get(t.Context(), "acme/chat", "d", []string{"a"})
		if !got.CreatedAt.Equal(d.CreatedAt) {
			t.Fatalf("%+v", got)
		}
		if hits := f.search(Query{Principals: []string{"a"}, Text: "braces"}); len(hits) != 0 {
			t.Fatal("old text still indexed")
		}
	})

	t.Run("long documents", func(t *testing.T) {
		f := newFixture(t, newStore, true)
		var b strings.Builder
		for i := range 40 {
			fmt.Fprintf(&b, "Sentence number %d talks about filler material. ", i)
		}
		b.WriteString("The needle hides here at the end.")
		for i := range 10 {
			fmt.Fprintf(&b, "Trailing sentence %d. ", i)
		}
		text := b.String()
		f.upsert(Document{Namespace: "acme/chat", ID: "long", Access: []string{Public}, Title: "Haystack", Text: text})
		for _, mode := range []Mode{Keyword, Hybrid} {
			hits := f.search(Query{Text: "needle", Mode: mode})
			if len(hits) != 1 {
				t.Fatalf("mode %d: %v", mode, ids(hits))
			}
			h := hits[0]
			if h.Chunk == 0 || text[h.Start:h.Start+len(h.Text)] != h.Text || !strings.Contains(marked(h.Snippet), "[needle]") {
				t.Fatalf("mode %d: %+v", mode, h)
			}
		}
		if hits := f.search(Query{Text: "haystack"}); len(hits) != 1 {
			t.Fatal("title not searchable")
		}
	})

	t.Run("vectors", func(t *testing.T) {
		f := newFixture(t, newStore, true)
		f.upsert(chatDocs()...)
		hits := f.search(Query{Principals: eng, Text: "database migrations finished", Mode: Vector})
		if len(hits) == 0 || hits[0].Document.ID != "en" || hits[0].VectorRank != 1 || hits[0].Similarity <= 0 || hits[0].Similarity > 1.0001 {
			t.Fatalf("%+v", hits)
		}
		hy := f.search(Query{Principals: eng, Text: "database migrations"})
		if len(hy) == 0 || hy[0].Document.ID != "en" || hy[0].KeywordRank != 1 || hy[0].VectorRank != 1 {
			t.Fatalf("%+v", hy)
		}
		vec, _ := f.emb.Embed(t.Context(), []string{"数据库迁移已经完成"})
		calls := f.emb.calls.Load()
		hits = f.search(Query{Principals: eng, Vector: vec[0]})
		if len(hits) == 0 || hits[0].Document.ID != "zh" || f.emb.calls.Load() != calls {
			t.Fatalf("%+v", hits)
		}
	})
}

func TestContractMemStore(t *testing.T) {
	runContract(t, func(*testing.T) Store { return NewMemStore() })
}
