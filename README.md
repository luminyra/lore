<img align="right" src="https://images.luminyra.dev/luminyra/github/lore/logo-v5.webp" alt="An open book with a coral ribbon bookmark." width="96" height="96">

# lore

[![Go Reference](https://pkg.go.dev/badge/github.com/luminyra/lore.svg)](https://pkg.go.dev/github.com/luminyra/lore)
[![CI](https://github.com/luminyra/lore/actions/workflows/ci.yml/badge.svg)](https://github.com/luminyra/lore/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/luminyra/lore)](https://goreportcard.com/report/github.com/luminyra/lore)
[![Go 1.27+](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/doc/devel/release)

lore searches what your service accumulates, such as chat messages, documents and an agent's memories, and only ever shows a caller what that caller may see. It stores everything in PostgreSQL through [cask](https://github.com/luminyra/cask), handles Chinese and Japanese as well as English, and adds vector search when you plug in an embedding model.

- **Search that works for Chinese.** PostgreSQL's built-in text search treats a Chinese sentence as one word. lore uses its own tokenizer, which needs no dictionary, and stores its terms in an ordinary indexed `tsvector`.
- **Access control in every query.** Each query carries the caller's principals, and the check happens in the same SQL statement that finds the matches. Results and snippets never come from a document the caller may not see. When you unshare a document, the next search no longer finds it.
- **Keyword, vector and hybrid search.** Plug in an `Embedder`, for example a call to an OpenAI-compatible `/v1/embeddings` endpoint. Vectors are stored in pgvector when it is installed, or as plain `bytea` and compared exactly when it is not. Hybrid search fuses the two rankings with reciprocal rank fusion.
- **Snippets with highlights.** Each hit has an excerpt around its first match, with the matched ranges marked as byte offsets or as UTF-16 offsets for JavaScript clients.
- **Chunking.** Long texts are split at paragraph and sentence boundaries, including Chinese and Japanese punctuation, with some overlap between chunks.
- **Agent memory.** `Memory` gives an agent `Remember` and `Recall` in its own namespace, with recent memories ranked higher.
- **An in-memory store** with the same behavior, for tests and examples.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/lore/cover.webp" alt="A magnifying glass picks out a highlighted passage in an open book." width="640"></p>

## Contents

- [When to use it](#when-to-use-it) · [Install](#install) · [Getting started](#getting-started)
- [Common tasks](#common-tasks) · [How it works](#how-it-works) · [Guarantees and limits](#guarantees-and-limits)
- [Performance](#performance) · [API at a glance](#api-at-a-glance) · [Development](#development)

## When to use it

Use lore when your search needs to:

- cover thousands to a few million passages that already live in PostgreSQL, so you don't run a separate search cluster,
- serve users who write Chinese, Japanese or Korean, or mix them with English,
- respect who may see what: each user's chats, shared documents, group membership,
- add semantic search with an embedding model you already call.

Consider something else when you need:

- **Linguistic analysis**, such as stemming in many languages, synonyms or typo tolerance. Use Elasticsearch, OpenSearch or Meilisearch. lore matches terms exactly: it only folds case and diacritics and reduces English plurals.
- **Hundreds of millions of documents.** Use a dedicated search engine or vector database.
- **Exact substring search.** If you need "contains this exact text", including punctuation, use `LIKE` or `pg_trgm`. lore matches words and CJK characters, not arbitrary byte sequences.

lore does not extract text from files, build knowledge graphs or call models itself. Your application does that and gives lore plain text and an `Embedder`.

## Install

```sh
go get github.com/luminyra/lore
```

lore requires Go 1.27 or later. Besides the standard library it uses only Luminyra's `cask` and `errs`. pgvector is optional, and lore talks to it through plain SQL, without a Go dependency.

## Getting started

Copy this into `main.go` and run it with `go run .`. It uses the in-memory store; [Use PostgreSQL](#use-postgresql) shows the production setup.

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/luminyra/lore"
)

func main() {
	ctx := context.Background()
	idx, err := lore.New(lore.Options{Store: lore.NewMemStore()})
	if err != nil {
		log.Fatal(err)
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
		log.Fatal(err)
	}
	for _, text := range []string{"database", "数据库"} {
		hits, err := idx.Search(ctx, lore.Query{
			Namespaces: []string{"acme/chat"},
			Principals: []string{"user:ann", "group:eng"}, // who is asking
			Text:       text,
		})
		if err != nil {
			log.Fatal(err)
		}
		for _, h := range hits {
			fmt.Println(h.Document.ID, h.Snippet.Text, h.Snippet.Highlights)
		}
	}
}
```

```text
m1 The database migration finished at noon. [{4 12}]
m2 数据库迁移在中午完成了。 [{0 9}]
```

Ann does not see `m3`. It belongs to Bob and is not shared with anyone.

## Common tasks

### Model your documents

```go
lore.Document{
	Namespace: "acme/chat/group-7",           // where it lives; queries name namespaces
	ID:        "msg-123",                     // unique within the namespace
	Owner:     "user:42",                     // always sees it
	Access:    []string{"group:7"},           // who else sees it; lore.Public for everyone
	Title:     "",                            // optional, searched with the highest weight
	Text:      "Shall we move the review to Friday?",
	Fields:    map[string]string{"author": "Ann Lee"}, // more searchable text, middle weight
	Metadata:  map[string]string{"kind": "group"},     // stored and filterable, not searched
	CreatedAt: sentAt,                        // zero means now; orders by Newest, weights recall
	ExpiresAt: time.Time{},                   // zero never expires
}
```

Principals and labels are opaque strings, so you choose the scheme: `user:42`, `group:7`, `role:admin`, `tenant:acme:staff`. A caller sees a document when one of these is true:

- its `Access` contains `lore.Public`,
- its `Access` contains one of the caller's principals,
- its `Owner` is one of the caller's principals.

Nothing else grants access. No principal sees everything, and an empty principal list sees only public documents.

A namespace is a scope you choose, such as an app, a tenant and a collection. Queries name one or more namespaces. A pattern ending in `/*` covers every namespace under a prefix: `acme/*` matches `acme/chat` and `acme/docs/2026`, but not `acme` itself.

### Index, update and delete

```go
err := idx.Upsert(ctx, docs...)                         // insert or replace by namespace and ID
n, err := idx.Delete(ctx, "acme/chat", "m1", "m2")       // by ID
n, err = idx.DeleteScope(ctx, lore.Scope{Namespace: "acme/*"})           // a tenant
n, err = idx.DeleteScope(ctx, lore.Scope{Owner: "user:42"})              // a user, everywhere
n, err = idx.DeleteScope(ctx, lore.Scope{Namespace: "acme/chat", Owner: "user:42"})
doc, err := idx.Get(ctx, "acme/chat", "m1", principals) // ErrNotFound unless visible
n, err = idx.Purge(ctx)                                 // delete expired documents
```

`Upsert` validates every document before it writes any. Each document is then written atomically, with all of its chunks. If only `Owner`, `Access`, `Metadata`, `CreatedAt` or `ExpiresAt` changed, lore updates the document row and does not chunk or embed the text again.

To mirror an edit or a recall in your chat system, upsert the new text or delete the document. Expired documents are invisible as soon as they expire. Run `Purge` from time to time, for example as a [tick](https://github.com/luminyra/tick) job, to reclaim the space.

### Share and unshare

```go
err := idx.SetAccess(ctx, "docs", "plan", []string{"user:bob", "group:7"}) // share
err = idx.SetAccess(ctx, "docs", "plan", nil)                              // only the owner now
```

`SetAccess` changes only the labels. A search that starts after it returns uses the new labels, with no index rebuild in between: see [Access control](#access-control).

### Search

<p align="center"><a href="https://images.luminyra.dev/luminyra/github/lore/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/lore/demo.webp" alt="Ann searches in English and Chinese. Both shared messages match their respective queries. Bob’s private note never appears in her results." width="760"></a></p>

```go
hits, err := idx.Search(ctx, lore.Query{
	Namespaces: []string{"acme/chat/*"},
	Principals: caller.Labels(),      // e.g. ["user:42", "group:7", "group:9"]
	Text:       "review friday",
	Match:      lore.All,             // every word (default) or lore.Any
	Sort:       lore.Relevance,       // or lore.Newest
	Owner:      "",                   // optional: only this owner's documents
	Metadata:   map[string]string{"kind": "group"}, // optional: exact metadata matches
	After:      time.Time{},          // optional: CreatedAt >= After
	Before:     time.Time{},          // optional: CreatedAt < Before
	Limit:      20,                   // default 20, at most 1000
	Offset:     0,
})
for _, h := range hits {
	h.Document          // the document without Text
	h.Text, h.Start     // the best chunk and its byte offset in the document's Text
	h.Snippet           // excerpt with Highlights
	h.Score             // orders the hits; comparable within one search only
	h.KeywordRank, h.VectorRank, h.Similarity
}
```

Query words match whole terms after normalization: `Queries` finds `query`, and `café` finds `Cafe`. A run of CJK characters must appear in a document as a whole: `数据库` finds `数据库迁移` but not `数据 库`. A single character, such as `猫`, finds every text that contains it. lore uses the first 64 terms of a query (`MaxQueryTerms`) and ignores the rest, so a pasted paragraph cannot make a search expensive.

`Sort: lore.Newest` orders keyword hits by `CreatedAt`. Leave `Text` empty to list the visible documents newest first, for a timeline or for paging through a chat.

### Show snippets in a UI

`Snippet.Text` is at most `Options.SnippetRunes` runes, 200 by default, counting a `…` on each side that was cut off. It starts a little before the first match. `Highlights` are sorted, non-overlapping byte ranges in `Snippet.Text`. Matches that the excerpt cuts off are not highlighted. For JavaScript or Swift clients, which index strings in UTF-16 code units, use `Snippet.UTF16()`:

```go
type item struct {
	Text   string      `json:"text"`
	Ranges []lore.Span `json:"match_ranges"`
}
it := item{Text: h.Snippet.Text, Ranges: h.Snippet.UTF16()}
```

Vector-only hits have no keyword match, so their snippet is the start of the chunk without highlights.

### Add vector search

Implement `Embedder`, or wrap a function with `lore.EmbedFunc`. lore embeds every chunk, with the document's title in front, when you upsert it, and embeds the query text when you search:

```go
embedder := lore.EmbedFunc(func(ctx context.Context, texts []string) ([][]float32, error) {
	// POST {"model": "text-embedding-3-small", "input": texts} to your gateway's
	// /v1/embeddings and return data[i].embedding in order.
	return callEmbeddings(ctx, texts)
})
idx, err := lore.New(lore.Options{
	Store:      store,
	Embedder:   embedder,
	EmbedderID: "text-embedding-3-small", // change it and the next Upsert of each document embeds again
	Dimensions: 1536,                     // optional check on every vector
	EmbedBatch: 64,                       // texts per Embed call
})
```

With an embedder, `Mode: lore.Auto`, the default, runs hybrid search. Use `lore.Keyword`, `lore.Vector` or `lore.Hybrid` to choose. A query can bring its own vector in `Query.Vector`. lore then does not call the embedder for the query, and a query with only a vector runs vector search.

Vector search always returns the nearest visible chunks, however distant they are. Use `Hit.Similarity` to drop weak matches, or use hybrid search, where documents that also match keywords rank first.

If the embedder fails, `Upsert` returns an error wrapping `ErrEmbedding` and writes nothing. If you index without an embedder and add one later, the next `Upsert` of each document embeds it. Until then, those documents can only be found by keyword.

### Use PostgreSQL

```go
db, err := cask.Open("pgx", cfg.Database, cask.Config{Dialect: cask.Postgres})
store, err := lore.NewPostgresStore(db, lore.PostgresOptions{
	Table:           "lore",             // tables lore_documents and lore_chunks
	Vector:          lore.VectorAuto,    // or VectorPgvector, VectorExact
	Dimensions:      1536,               // sizes the pgvector column and enables HNSW
	CreateExtension: true,               // allow CREATE EXTENSION vector
})
if err := store.CreateTables(ctx); err != nil { // idempotent; run at start-up
	return err
}
idx, err := lore.New(lore.Options{Store: store, Embedder: embedder})
```

Any `database/sql` driver for PostgreSQL works, such as `github.com/jackc/pgx/v5/stdlib`. `CreateTables` creates the tables and indexes if they are missing. It takes an advisory lock, so several instances can start at once. If your deployment runs migrations with a separate tool, use the statements from `store.Schema(lore.VectorPgvector)` or `store.Schema(lore.VectorExact)` and still call `CreateTables` at start-up, where it finds the tables and settles the mode. Calling the store before `CreateTables` returns `ErrNotMigrated`.

lore's operations join a cask transaction in the context, so a document can be indexed in the same transaction as the business row it describes:

```go
err := db.Tx(ctx, func(ctx context.Context) error {
	if err := messages.Insert(ctx, &msg); err != nil {
		return err
	}
	return idx.Upsert(ctx, lore.Document{Namespace: ns, ID: msg.ID, Text: msg.Text /* ... */})
})
```

Indexing inside the transaction keeps the search index exactly in step with your data. With an embedder, though, the embedding call runs while the transaction is open. For long texts, index after commit with `db.AfterCommit`, or through an outbox.

### Give an agent memory

```go
mem, err := lore.NewMemory(idx, lore.MemoryOptions{
	Namespace: "agents/42/memory",
	Principal: "agent:42",         // owns the memories and recalls as this principal
	Access:    []string{"user:7"}, // optional: the agent's human can search them too
	TTL:       90 * 24 * time.Hour,
	HalfLife:  7 * 24 * time.Hour, // recency halves every week
	Recency:   0.3,                // 30% of the score comes from recency
})
ids, err := mem.Remember(ctx, lore.Memo{Text: "The user prefers green tea.", Metadata: map[string]string{"src": "chat"}})
recalled, err := mem.Recall(ctx, "what does the user drink?", 5)
n, err := mem.Forget(ctx, ids...)
n, err = mem.Clear(ctx)
```

`Recall` searches for three times `limit` hits and then re-ranks them. Each hit's relevance is scaled so that the best one is 1, and recency is `0.5^(age/HalfLife)`. The final score is `(1-Recency)×relevance + Recency×recency`. An empty query returns the newest memories. `Memo.ID` is a time-ordered UUID unless you set it, and remembering an existing ID replaces that memory.

## How it works

### Tokenizer

`lore.Tokenize` splits text into terms, using no dictionary:

| Input | Terms |
| --- | --- |
| `Queries über Cafés` | `query` `uber` `cafe` |
| `don't John's` | `dont` `john` |
| `ＧＰＴ－４ｏ` (full width) | `gpt` `4o` |
| `数据库` | `数` `数据` `据` `据库` `库` |
| `東京タワー` | `東` `東京` `京` `京タ` `タ` `タワ` `ワ` `ワー` `ー` |
| `用Go写` | `用` `go` `写` |

- **Words** are runs of letters and digits outside the CJK scripts, in any alphabet. They are lowercased, full-width forms become ASCII, the diacritics of Latin letters are removed (`ß` becomes `ss`, `æ` becomes `ae`), apostrophes are dropped, and so is a possessive `'s`. Common English plurals are reduced: `-ies` to `-y`, `-sses`, `-xes`, `-ches` and `-shes` lose `-es`, and other words lose a final `s`, except after `ss`, `us` or `is`. This is not a stemmer: `running` and `run` stay different. Because queries go through the same rules, a reduction that produces a non-word, such as `james` to `jame`, still matches.
- **CJK runs** are Han, Hiragana, Katakana and Hangul characters. Each character is indexed alone (a unigram) and paired with the next one (a bigram). A query run of one character searches its unigram. A longer run searches its bigrams as a phrase at consecutive positions, so it matches exactly the texts that contain the whole run, wherever the word boundaries fall.
- Everything else, including punctuation, symbols and emoji, separates terms. Terms longer than 64 runes are cut, the same way on both sides.

Every term has a position. Within a chunk, the title comes first, then the fields in key order, then the chunk's text, with gaps between them so that a phrase never spans two of them.

### Why a `tsvector` of lore's terms

PostgreSQL's parsers do not segment Chinese or Japanese. Extensions such as zhparser and pg_jieba do, but they need to be installed on the server, are hard to find on managed databases, and handle one language each. lore tokenizes in Go and stores the result in a `tsvector` column: it writes the tsvector literal itself (`'数据':3 '据库':4 'title':1A`), so PostgreSQL stores exactly lore's terms, positions and weights and does no parsing. A query becomes a `tsquery` literal such as `('数据' <-> '据库') & ('billing')`.

The alternative, a table with one row per term and chunk, could support exact BM25 but costs much more. It holds tens of rows per message, every write rewrites them, and BM25's document frequencies need statistics that would have to stay consistent with visibility. With the `tsvector` approach:

- one GIN index on one column, which PostgreSQL maintains with each row in the same transaction,
- phrase queries (`<->`) and weights (A for titles, B for fields, D for text) come built in,
- ranking uses `ts_rank` with length normalization, which looks only at the matching chunk. A score therefore never depends on documents the caller cannot see.

`MemStore` ranks with BM25 computed over the chunks the caller can see. The two stores agree on which documents match, but not always on their order.

### Storage

| Table | Holds |
| --- | --- |
| `<prefix>_documents` | one row per document: namespace, ID, owner, `access text[]`, title, text, fields and metadata as `jsonb`, content hash, timestamps, expiry |
| `<prefix>_chunks` | one row per chunk: its text and byte offset, `terms tsvector`, `embedding` |

Indexes: GIN on `access`, on `terms`, and on `(owner, namespace)`; B-tree on `(namespace, created_at)` and on expiry. The chunks table references its document `ON DELETE CASCADE`. With pgvector and a fixed `Dimensions` of at most 2,000, there is also an HNSW index with `vector_cosine_ops`. pgvector cannot build an HNSW index over more dimensions, so above 2,000 the search scans exactly.

### Vector modes

| Mode | Column | Search | Use when |
| --- | --- | --- | --- |
| `VectorPgvector` | `vector(N)`, or `vector` without `Dimensions` | `ORDER BY embedding <=> $q LIMIT k`, through HNSW when sized | the extension is available, at any size |
| `VectorExact` | `bytea` (little-endian float32) | streams the visible vectors and computes cosine similarity in Go, then fetches the best chunks | there is no extension, or up to roughly 50,000 visible chunks per search |
| `VectorAuto` | | pgvector if the extension is installed, or can be created with `CreateExtension`; exact otherwise | the default |

An existing table keeps the mode it was created with. A different explicit mode, or a different `Dimensions`, makes `CreateTables` fail with `ErrInvalid`. `store.VectorMode()` reports the mode in use.

HNSW is approximate, and pgvector applies the access and namespace conditions after the index scan. With pgvector 0.8 or later, lore enables `hnsw.iterative_scan = relaxed_order` for the search, so the scan keeps going until it has enough visible rows. With older versions, a query whose caller sees only a small part of a large table can return fewer hits than `Limit`. Exact mode never misses.

### A search, step by step

1. The query is validated and its text turned into phrases.
2. Each retriever asks the store for up to `max(Candidates, Offset+Limit)` documents, keeping the best chunk of each. `Candidates` is 100 by default. The keyword retriever runs one SQL statement that matches the `tsquery`, filters namespaces, visibility, expiry and the optional conditions, ranks, and picks each document's best chunk with a window function. The vector retriever filters the same way. Both run in a read-only transaction with `plan_cache_mode = force_custom_plan`, or set it in the transaction you pass, so that PostgreSQL plans each search for its terms and namespaces. Keyword searches on a cask replica run without a transaction; set `plan_cache_mode` in the replica's connection string there.
3. lore checks every candidate against the caller's principals in Go, as a second line of defense.
4. With both retrievers, results are fused by reciprocal rank fusion, `Σ 1/(k + rank)` with `k = 60`. Ties go to the newest document.
5. The page is cut out and snippets are built from each hit's chunk.

### Access control

Visibility is a condition in the very statement that finds candidates. In SQL:

```sql
(d.access && $labels OR d.owner <> '' AND d.owner = ANY($principals))
AND (d.expires_at IS NULL OR d.expires_at > $now)
```

`$labels` is the caller's principals plus `public`. Chunks carry no copy of the labels. Every query joins a chunk to its document's current row, so changing `access` changes visibility with nothing else to update. The same holds for snippets: they are cut from the text of a chunk that passed this check. In exact vector mode, both statements run in one repeatable-read snapshot and both apply the check.

## Guarantees and limits

- **Visibility.** A hit, its `Text` and its `Snippet` come only from a document the query's principals may see, that has not expired, and that lies in a queried namespace. `Get` reports `ErrNotFound` alike for a missing, an expired and an invisible document, so a caller cannot probe for documents it may not see.
- **Revocation.** Once `SetAccess`, an `Upsert` with new labels, or a delete has returned, every search that starts afterwards uses the new state. A search already running when the change commits may still return the document. That is the usual read-committed behavior, and lore does not cache.
- **Atomic writes.** Each document, with its chunks, terms and vectors, is replaced in one transaction. On PostgreSQL, `Upsert` with several documents is atomic across them only inside a cask transaction.
- **Scores** are comparable within one search only. Keyword scores are `ts_rank` on PostgreSQL and BM25 on `MemStore`. Vector scores are cosine similarity. Hybrid scores come from reciprocal rank fusion.
- **Paging** by `Offset` is exact for keyword search. `Offset` is at most `lore.MaxOffset` (10,000), because each retriever reads `Offset+Limit` candidates. In hybrid search, a deep page can shift if documents change between requests. Use `Sort: lore.Newest` with `Before` for stable timelines.
- **Limits.** Namespace, ID, owner, labels and keys can be up to 256 bytes each, with at most 256 labels per document. Text can be up to 4 MiB, and title, field and metadata values up to 64 KiB each. All strings must be valid UTF-8 without NUL bytes, which PostgreSQL rejects. A search returns at most 1,000 hits and uses at most 64 query terms. PostgreSQL ignores positions above 16,383 and keeps at most 256 positions per term in a chunk. At the default chunk size, neither limit is reached.
- **Not included:** typo tolerance, synonyms, language-specific stemming, highlighting in titles and fields, and faceting. Snippet highlights mark the terms lore matched, not arbitrary substrings.

## Performance

On an Apple M4 with Go 1.27.5:

| Operation | Time |
| --- | ---: |
| Tokenize 1 KB of mixed English and Chinese | 18 µs (52 MB/s) |
| Split 19 KB into chunks | 0.32 ms (59 MB/s) |
| `MemStore` keyword search over 1,000 messages | 0.9 ms |

On PostgreSQL 18.7 in a local container, the `TestIntegrationScale` test (`LORE_SCALE=100000`, run with `-race`) loaded 100,000 short messages in 50 namespaces and then searched them:

| Search | Time |
| --- | ---: |
| `数据库 billing`, 3 principals, all namespaces | 38 ms |
| `database` in one namespace, newest first | 13 ms |
| `迁移`, 50 principals, all namespaces (10,000 matches ranked) | 148 ms |
| `deploy lunch` with `Match: Any`, 50 principals (20,000 matches ranked) | 170 ms |

A search ranks every chunk that matches and is visible, so its cost grows with the number of matches. Narrow broad searches by namespace, owner or time, or use `Sort: Newest` with `Before`.

## API at a glance

| | |
| --- | --- |
| `New(Options) (*Index, error)` | An index over a store, with an optional embedder |
| `Index.Upsert`, `Delete`, `DeleteScope`, `SetAccess`, `Get`, `Purge` | Write, remove, share and read documents |
| `Index.Search(ctx, Query) ([]Hit, error)` | Keyword, vector or hybrid search with access control |
| `NewPostgresStore(*cask.DB, PostgresOptions)`, `CreateTables`, `Schema`, `VectorMode` | The PostgreSQL store |
| `NewMemStore()` | The in-memory store |
| `Embedder`, `EmbedFunc` | Plug in an embedding model |
| `NewMemory(*Index, MemoryOptions)`, `Remember`, `Recall`, `Forget`, `Clear` | Agent memory with recency |
| `Tokenize`, `Terms`, `Chunker.Split` | The building blocks, usable on their own |
| `Snippet.UTF16()` | Highlight ranges for UTF-16 clients |
| `ErrInvalid`, `ErrNotFound`, `ErrEmbedding`, `ErrNoVectors`, `ErrNotMigrated` | Errors, with codes `LORE_*` |

## Development

Run `make check` for formatting, module tidiness, vet, `go fix`, race tests with coverage and a short fuzz of the tokenizer, snippets and chunker. `make integration` runs the same contract suite as `MemStore` against two disposable containers: PostgreSQL 18.7 without pgvector, where `VectorAuto` falls back to exact mode, and `pgvector/pgvector:pg18`, in all three vector modes. Set `LORE_SCALE=100000 RUN=TestIntegrationScale` to repeat the scale measurement. `make bench` runs the Go benchmarks.
