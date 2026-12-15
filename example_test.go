package lore_test

import (
	"context"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/luminyra/lore"
)

func Example() {
	ctx := context.Background()
	idx, err := lore.New(lore.Options{Store: lore.NewMemStore()})
	if err != nil {
		panic(err)
	}
	err = idx.Upsert(ctx,
		lore.Document{Namespace: "acme/chat", ID: "m1", Owner: "user:ann", Access: []string{"group:eng"},
			Text: "The database migration finished at noon."},
		lore.Document{Namespace: "acme/chat", ID: "m2", Owner: "user:bob", Access: []string{"group:eng"},
			Text: "数据库迁移在中午完成了。"},
		lore.Document{Namespace: "acme/chat", ID: "m3", Owner: "user:bob",
			Text: "Private note: the database password rotates monthly."},
	)
	if err != nil {
		panic(err)
	}
	for _, text := range []string{"database", "数据库"} {
		hits, err := idx.Search(ctx, lore.Query{
			Namespaces: []string{"acme/chat"},
			Principals: []string{"user:ann", "group:eng"},
			Text:       text,
		})
		if err != nil {
			panic(err)
		}
		for _, h := range hits {
			fmt.Println(h.Document.ID, highlight(h.Snippet))
		}
	}
	// Output:
	// m1 The [database] migration finished at noon.
	// m2 [数据库]迁移在中午完成了。
}

// highlight brackets the highlighted parts of a snippet.
func highlight(s lore.Snippet) string {
	var b strings.Builder
	last := 0
	for _, h := range s.Highlights {
		b.WriteString(s.Text[last:h.Start] + "[" + s.Text[h.Start:h.End] + "]")
		last = h.End
	}
	b.WriteString(s.Text[last:])
	return b.String()
}

func ExampleTokenize() {
	for _, t := range lore.Tokenize("Queries über 東京タワー") {
		fmt.Printf("%s ", t.Term)
	}
	fmt.Println()
	// Output: query uber 東 東京 京 京タ タ タワ ワ ワー ー
}

func ExampleChunker_Split() {
	c := lore.Chunker{MaxRunes: 30, OverlapRunes: -1}
	for _, chunk := range c.Split("First sentence here. Second one follows.\n\n第二段。很短。") {
		fmt.Printf("%q\n", chunk.Text)
	}
	// Output:
	// "First sentence here."
	// "Second one follows."
	// "第二段。很短。"
}

func ExampleIndex_SetAccess() {
	ctx := context.Background()
	idx, _ := lore.New(lore.Options{Store: lore.NewMemStore()})
	_ = idx.Upsert(ctx, lore.Document{Namespace: "docs", ID: "plan", Owner: "user:ann",
		Access: []string{"user:bob"}, Text: "Launch plan for March"})
	bob := lore.Query{Namespaces: []string{"docs"}, Principals: []string{"user:bob"}, Text: "launch"}

	hits, _ := idx.Search(ctx, bob)
	fmt.Println("shared:", len(hits))
	_ = idx.SetAccess(ctx, "docs", "plan", nil) // unshare
	hits, _ = idx.Search(ctx, bob)
	fmt.Println("unshared:", len(hits))
	// Output:
	// shared: 1
	// unshared: 0
}

// toyEmbedder hashes words into a small vector. A real application calls an
// embedding model instead.
var toyEmbedder = lore.EmbedFunc(func(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		v := make([]float32, 64)
		for _, term := range lore.Terms(text) {
			h := fnv.New32a()
			h.Write([]byte(term))
			v[h.Sum32()%64]++
		}
		v[63] += 0.01
		out[i] = v
	}
	return out, nil
})

func ExampleIndex_Search_hybrid() {
	ctx := context.Background()
	idx, _ := lore.New(lore.Options{Store: lore.NewMemStore(), Embedder: toyEmbedder, EmbedderID: "toy"})
	_ = idx.Upsert(ctx,
		lore.Document{Namespace: "kb", ID: "a", Access: []string{lore.Public}, Title: "Refunds", Text: "Refunds are paid within five days."},
		lore.Document{Namespace: "kb", ID: "b", Access: []string{lore.Public}, Title: "Shipping", Text: "Orders ship the next day."},
	)
	hits, _ := idx.Search(ctx, lore.Query{Namespaces: []string{"kb"}, Text: "refund"})
	fmt.Println(hits[0].Document.ID, hits[0].KeywordRank, hits[0].VectorRank)
	// Output: a 1 1
}

func ExampleMemory() {
	ctx := context.Background()
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	idx, _ := lore.New(lore.Options{Store: lore.NewMemStore(), Now: func() time.Time { return now }})
	mem, _ := lore.NewMemory(idx, lore.MemoryOptions{Namespace: "agents/42/memory", Principal: "agent:42"})
	_, _ = mem.Remember(ctx,
		lore.Memo{ID: "old", Text: "The user prefers tea.", At: now.AddDate(0, -2, 0)},
		lore.Memo{ID: "new", Text: "The user now prefers green tea.", At: now.AddDate(0, 0, -1)},
	)
	recalled, _ := mem.Recall(ctx, "tea", 2)
	for _, r := range recalled {
		fmt.Println(r.ID, r.Text)
	}
	// Output:
	// new The user now prefers green tea.
	// old The user prefers tea.
}
