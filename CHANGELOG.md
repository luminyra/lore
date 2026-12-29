# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.3.1] - 2026-12-29

Released as `v0.3.1`.

### Dependencies

- [`lore`](https://github.com/luminyra/lore/compare/v0.3.0...v0.3.1) updates its Go module dependencies, including `cask v0.8.1`.

## [0.3.0] - 2026-12-23

Released as `v0.3.0`.

### Changed

- **Breaking:** `PostgresStore.Migrate` is now `PostgresStore.CreateTables`, the name that the other Luminyra libraries use. It does the same; rename the call.
- `PostgresOptions.Table` may contain upper-case letters, which are folded to lower case as PostgreSQL does.
- Requires cask v0.8.0, for `cask.SplitName`.
- On PostgreSQL, searches over namespace patterns match them with an escaped `LIKE` each instead of `starts_with`, whose selectivity the planner cannot estimate, so broad patterns such as `acme/*` keep using the full-text and HNSW indexes. Results are the same.
- PostgreSQL searches set `plan_cache_mode = force_custom_plan` for their transaction, so a prepared statement is not reused with a generic plan that ignores the terms and namespaces. Keyword searches now run in a read-only transaction for it, three more round trips; in a transaction of the caller's, the setting lasts until it ends. On a cask replica, which runs no transactions, keyword searches go without the setting.

## [0.2.0] - 2026-12-20

Released as `v0.2.0`.

### Added

- `MaxOffset`, the largest `Query.Offset`.

### Changed

- `Query.Offset` is at most `MaxOffset` (10,000) instead of 100,000. Each retriever reads `Offset+Limit` candidates, and a deeper page made pgvector read about 400,000 rows and exact vector search sort them all in memory. Page further with `Sort: Newest` and `Before`.
- The `Upsert` doc comment states that a batch is written document by document; wrap it in a cask transaction on PostgreSQL to make it atomic.

## [0.1.1] - 2026-12-19

Released as `v0.1.1`.

### Changed

- lore requires cask v0.6.0 and the latest releases of its other dependencies.

## [0.1.0] - 2026-12-15

Released as `v0.1.0`.

### Added

- `Index` with `Upsert`, `Delete`, `DeleteScope`, `SetAccess`, `Get`, `Purge` and `Search`: keyword, vector and hybrid search with reciprocal rank fusion, filters by namespace (with `/*` prefixes), owner, metadata and creation time, relevance or newest-first order, and paging.
- Access control on every query: a document is visible to its owner, to holders of one of its access labels, or to everyone with `Public`, checked in the same read that finds candidates and again in Go; label changes apply to the next search.
- `Tokenize` and `Terms`: a dictionary-free tokenizer with case and Latin diacritic folding, full-width normalization, English plural reduction, and unigrams plus bigrams for Han, Hiragana, Katakana and Hangul.
- `Chunker`: paragraph- and sentence-aware chunking, including CJK punctuation, with overlap.
- Snippets with highlighted matches as byte ranges and, through `Snippet.UTF16`, UTF-16 ranges.
- `Embedder` and `EmbedFunc`, with batching, dimension checks and unit normalization; changing `Options.EmbedderID` or the chunker re-embeds on the next upsert, and metadata-only upserts skip chunking and embedding.
- `PostgresStore` on cask: a `tsvector` of lore's own terms with a GIN index, ranked by `ts_rank`; vectors in pgvector (with HNSW when sized, iterative scans on pgvector 0.8+) or as `bytea` compared exactly; idempotent, concurrency-safe `Migrate` and `Schema`.
- `MemStore`, an in-memory store with BM25 ranking over visible chunks.
- `Memory` with `Remember`, `Recall`, `Forget` and `Clear`: agent memory in one namespace with recency weighting and optional TTL.
