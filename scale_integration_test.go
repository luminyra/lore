//go:build integration

package lore

import (
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"
)

// TestIntegrationScale loads LORE_SCALE short messages and times searches.
// It is skipped unless LORE_SCALE is set.
func TestIntegrationScale(t *testing.T) {
	n, _ := strconv.Atoi(os.Getenv("LORE_SCALE"))
	if n == 0 {
		t.Skip("set LORE_SCALE to the number of messages")
	}
	store := pgFactory("POSTGRES_DSN", PostgresOptions{}, VectorExact)(t)
	idx, _ := New(Options{Store: store})
	ctx := t.Context()
	words := []string{"deploy", "billing", "database", "lunch", "review", "迁移", "数据库", "会议", "周报", "東京"}
	start := time.Now()
	batch := make([]Document, 0, 500)
	for i := range n {
		batch = append(batch, Document{Namespace: fmt.Sprintf("chat/%d", i%50), ID: strconv.Itoa(i), Owner: fmt.Sprintf("user:%d", i%200),
			Access:    []string{fmt.Sprintf("group:%d", i%50)},
			Text:      fmt.Sprintf("message %d about %s and %s with %s", i, words[i%10], words[(i/10)%10], words[(i/100)%10]),
			CreatedAt: contractNow.Add(-time.Duration(i) * time.Second)})
		if len(batch) == cap(batch) || i == n-1 {
			if err := idx.Upsert(ctx, batch...); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	t.Logf("loaded %d messages in %v", n, time.Since(start))
	if _, err := store.(*PostgresStore).db.Exec(ctx, "ANALYZE "+store.(*PostgresStore).docs+"; ANALYZE "+store.(*PostgresStore).chunks); err != nil {
		t.Fatal(err)
	}
	for _, q := range []Query{
		{Namespaces: []string{"chat/*"}, Principals: []string{"group:1", "group:2", "group:3"}, Text: "数据库 billing"},
		{Namespaces: []string{"chat/7"}, Principals: []string{"group:7"}, Text: "database", Sort: Newest},
		{Namespaces: []string{"chat/*"}, Principals: allGroups(), Text: "迁移"},
		{Namespaces: []string{"chat/*"}, Principals: allGroups(), Text: "deploy lunch", Match: Any},
	} {
		start := time.Now()
		hits, err := idx.Search(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%q (%d principals, sort %d): %d hits in %v", q.Text, len(q.Principals), q.Sort, len(hits), time.Since(start))
	}
}

func allGroups() []string {
	var out []string
	for i := range 50 {
		out = append(out, fmt.Sprintf("group:%d", i))
	}
	return out
}
