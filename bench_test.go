package lore

import (
	"fmt"
	"strings"
	"testing"
)

var benchText = strings.Repeat("The migration of the billing database finished before lunch. ", 8) +
	strings.Repeat("数据库迁移已经完成，大家可以继续工作。", 8)

func BenchmarkTokenize(b *testing.B) {
	b.SetBytes(int64(len(benchText)))
	for b.Loop() {
		Tokenize(benchText)
	}
}

func BenchmarkSplit(b *testing.B) {
	text := strings.Repeat(benchText+"\n\n", 20)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		Chunker{}.Split(text)
	}
}

func BenchmarkMemStoreSearch(b *testing.B) {
	idx, _ := New(Options{Store: NewMemStore()})
	for i := range 1000 {
		err := idx.Upsert(b.Context(), Document{Namespace: "n", ID: fmt.Sprint(i), Access: []string{"g"},
			Text: fmt.Sprintf("message %d about the database and 数据库 number %d", i, i%17)})
		if err != nil {
			b.Fatal(err)
		}
	}
	q := Query{Namespaces: []string{"n"}, Principals: []string{"g"}, Text: "database 数据库", Limit: 20}
	for b.Loop() {
		if _, err := idx.Search(b.Context(), q); err != nil {
			b.Fatal(err)
		}
	}
}
