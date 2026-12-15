package lore

import (
	"context"
	"maps"
	"slices"
	"time"
)

// Store keeps documents, their chunks, terms and vectors, and finds
// candidates for a query, applying access control in the same read. Use
// [NewMemStore] for tests and small programs and [NewPostgresStore] for
// production. Its methods are unexported: an Index is the way to use one.
type Store interface {
	// write replaces a document and all its chunks atomically.
	write(ctx context.Context, w writeOp) error
	// touch updates what a write changes besides the content, if the stored
	// content hash equals hash, and reports whether it did.
	touch(ctx context.Context, d Document, hash string, now time.Time) (bool, error)
	remove(ctx context.Context, namespace string, ids []string) (int, error)
	removeScope(ctx context.Context, s Scope) (int, error)
	setAccess(ctx context.Context, namespace, id string, access []string, now time.Time) error
	get(ctx context.Context, namespace, id string, f filter) (Document, error)
	keyword(ctx context.Context, f filter, q keywordQuery) ([]candidate, error)
	nearest(ctx context.Context, f filter, vec []float32, k int) ([]candidate, error)
	purge(ctx context.Context, now time.Time) (int, error)
}

type writeOp struct {
	doc    Document // normalized; CreatedAt zero keeps the stored value
	hash   string
	chunks []chunkRow
	now    time.Time
}

// posting is one occurrence of a term: its position and weight, 'A' for the
// title, 'B' for fields and 'D' for the body, as in a PostgreSQL tsvector.
type posting struct {
	pos    int
	weight byte
}

type chunkRow struct {
	seq, start int
	text       string
	terms      map[string][]posting
	vector     []float32 // nil without an embedder
}

// filter is the part of a query that decides which documents qualify. It
// always carries the caller's principals.
type filter struct {
	ns            namespaces
	principals    []string
	owner         string
	after, before time.Time
	metadata      map[string]string
	now           time.Time
}

func (f filter) admits(d Document) bool {
	return f.ns.match(d.Namespace) &&
		visible(d.Owner, d.Access, f.principals) &&
		!d.expired(f.now) &&
		(f.owner == "" || d.Owner == f.owner) &&
		(f.after.IsZero() || !d.CreatedAt.Before(f.after)) &&
		(f.before.IsZero() || d.CreatedAt.Before(f.before)) &&
		containsAll(d.Metadata, f.metadata)
}

func containsAll(have, want map[string]string) bool {
	for k, v := range want {
		if got, ok := have[k]; !ok || got != v {
			return false
		}
	}
	return true
}

type keywordQuery struct {
	groups []group // empty lists documents, newest first
	all    bool
	newest bool
	limit  int
}

// candidate is the best chunk of one document for one retriever.
type candidate struct {
	doc   Document // without Text
	seq   int
	start int
	text  string
	score float64
}

type docKey struct{ namespace, id string }

func (c candidate) key() docKey { return docKey{c.doc.Namespace, c.doc.ID} }

// bestPerDocument keeps each document's highest scoring chunk, ordered by
// score, then newest, then key, and returns at most k.
func bestPerDocument(cands []candidate, k int) []candidate {
	best := make(map[docKey]candidate)
	for _, c := range cands {
		if b, ok := best[c.key()]; !ok || c.score > b.score || c.score == b.score && c.seq < b.seq {
			best[c.key()] = c
		}
	}
	out := slices.Collect(maps.Values(best))
	sortCandidates(out)
	if len(out) > k {
		out = out[:k]
	}
	return out
}

func sortCandidates(cs []candidate) {
	slices.SortFunc(cs, func(a, b candidate) int {
		switch {
		case a.score != b.score:
			if a.score > b.score {
				return -1
			}
			return 1
		case !a.doc.CreatedAt.Equal(b.doc.CreatedAt):
			return b.doc.CreatedAt.Compare(a.doc.CreatedAt)
		case a.doc.Namespace != b.doc.Namespace:
			if a.doc.Namespace < b.doc.Namespace {
				return -1
			}
			return 1
		case a.doc.ID != b.doc.ID:
			if a.doc.ID < b.doc.ID {
				return -1
			}
			return 1
		}
		return 0
	})
}

func sortNewest(cs []candidate) {
	slices.SortFunc(cs, func(a, b candidate) int {
		if c := b.doc.CreatedAt.Compare(a.doc.CreatedAt); c != 0 {
			return c
		}
		if a.doc.Namespace != b.doc.Namespace {
			if a.doc.Namespace < b.doc.Namespace {
				return -1
			}
			return 1
		}
		if a.doc.ID < b.doc.ID {
			return -1
		}
		if a.doc.ID > b.doc.ID {
			return 1
		}
		return 0
	})
}

// maxPosition is the largest position a PostgreSQL tsvector stores.
const maxPosition = 16383

// positionGap separates the title, the fields and the body so that a
// phrase never matches across them.
const positionGap = 64

// chunkTerms indexes a chunk: the title first, then the fields in key
// order, then the chunk's text.
func chunkTerms(title string, fields map[string]string, body string) map[string][]posting {
	terms := make(map[string][]posting)
	base := 0
	add := func(text string, weight byte) {
		last := 0
		analyze(text, func(t Token) {
			pos := min(base+t.Pos, maxPosition)
			terms[t.Term] = append(terms[t.Term], posting{pos, weight})
			last = t.Pos
		})
		if last > 0 {
			base += last + positionGap
		}
	}
	add(title, 'A')
	for _, k := range slices.Sorted(maps.Keys(fields)) {
		add(fields[k], 'B')
	}
	add(body, 'D')
	return terms
}
