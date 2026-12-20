package lore

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/errs"
)

// Mode selects the retrievers of a search.
type Mode uint8

const (
	// Auto searches with both retrievers when vectors are available and the
	// query has text, by keyword when only text is available, and by vector
	// when only a query vector is.
	Auto Mode = iota
	// Keyword matches terms.
	Keyword
	// Vector ranks by cosine similarity to the query's embedding.
	Vector
	// Hybrid runs both and fuses their rankings with reciprocal rank fusion.
	Hybrid
)

// Match says how many query terms a keyword hit needs.
type Match uint8

const (
	// All needs every word of the query, and every CJK run as a whole.
	All Match = iota
	// Any needs at least one, ranking documents that match more higher.
	Any
)

// Sort orders the results.
type Sort uint8

const (
	// Relevance orders by score, best first.
	Relevance Sort = iota
	// Newest orders keyword hits by CreatedAt, newest first. With an empty
	// query text it lists every visible document.
	Newest
)

// MaxLimit is the most results one search returns.
const MaxLimit = 1000

// MaxOffset is the largest Query.Offset. Each retriever reads at least
// Offset+Limit candidates, so deep pages cost more; page further with
// Sort: Newest and Before.
const MaxOffset = 10 * MaxLimit

// Query is a search request. Namespaces is required, and Principals decides
// what the caller may see: a document qualifies only if its Access holds
// Public or one of the principals, or its Owner is one of them.
type Query struct {
	// Namespaces to search; a name ending in "/*" covers every namespace
	// under that prefix.
	Namespaces []string
	// Principals are every label the caller holds, such as its user ID and
	// its groups. Without principals a query sees only Public documents;
	// there is no wildcard that sees everything.
	Principals []string
	// Text is what to look for.
	Text string
	// Vector is an embedding of the query made by the caller. When set, the
	// Embedder is not called.
	Vector []float32
	Mode   Mode
	Match  Match
	Sort   Sort
	// Owner, if set, keeps only documents with this owner.
	Owner string
	// Metadata keeps only documents whose metadata holds every pair.
	Metadata map[string]string
	// After keeps documents created at or after it; Before keeps those
	// created strictly before it.
	After, Before time.Time
	// Limit is the number of hits, 20 by default and at most MaxLimit.
	Limit int
	// Offset skips that many hits, for paging; at most MaxOffset.
	Offset int
}

// Hit is one document found by a search, with its best chunk.
type Hit struct {
	// Document is the matched document without its Text.
	Document Document
	// Chunk is the number of the best chunk, from 0.
	Chunk int
	// Text is the chunk's text, and Start its byte offset in the document.
	Text  string
	Start int
	// Snippet is an excerpt of Text around the first keyword match, with the
	// matches highlighted. Vector-only hits get the start of Text.
	Snippet Snippet
	// Score orders the hits: the keyword score for keyword searches, the
	// cosine similarity for vector searches and the fused score for hybrid
	// ones. Scores are comparable within one search only.
	Score float64
	// KeywordRank and VectorRank are the hit's rank, from 1, in each
	// retriever; 0 means that retriever did not return it.
	KeywordRank, VectorRank int
	// Similarity is the cosine similarity of the chunk to the query vector
	// when VectorRank is not 0.
	Similarity float64
}

// Validate reports whether the query can run. Errors wrap [ErrInvalid].
func (q Query) Validate() error {
	_, err := q.filter(time.Time{})
	if err != nil {
		return err
	}
	switch {
	case q.Mode > Hybrid:
		return invalid("unknown mode")
	case q.Match > Any:
		return invalid("unknown match")
	case q.Sort > Newest:
		return invalid("unknown sort")
	case q.Limit < 0 || q.Limit > MaxLimit:
		return invalid("limit out of range")
	case q.Offset < 0 || q.Offset > MaxOffset:
		return invalid("offset out of range")
	case q.Sort == Newest && (q.Mode == Vector || q.Mode == Hybrid):
		return invalid("newest order needs a keyword search")
	case strings.TrimSpace(q.Text) == "" && q.Vector == nil && q.Sort != Newest:
		return invalid("query is empty")
	case len(q.Text) > MaxValueBytes:
		return invalid("query text is too long")
	}
	return checkText("query text", q.Text, MaxValueBytes)
}

func (q Query) filter(now time.Time) (filter, error) {
	ns, err := parseNamespaces(q.Namespaces)
	if err != nil {
		return filter{}, err
	}
	if err := checkKey("owner", q.Owner, false); err != nil {
		return filter{}, err
	}
	for _, p := range q.Principals {
		if err := checkKey("principal", p, false); err != nil {
			return filter{}, err
		}
	}
	for k, v := range q.Metadata {
		if err := checkKey("metadata key", k, true); err != nil {
			return filter{}, err
		}
		if err := checkText("metadata "+k, v, MaxValueBytes); err != nil {
			return filter{}, err
		}
	}
	return filter{
		ns:         ns,
		principals: labels(q.Principals),
		owner:      q.Owner,
		after:      normTime(q.After),
		before:     normTime(q.Before),
		metadata:   maps.Clone(q.Metadata),
		now:        now,
	}, nil
}

// Search finds the documents that match q and that the caller may see.
// Access is checked in the same read that finds the candidates, and checked
// again on every candidate before it becomes a hit, so neither a hit nor a
// snippet ever comes from a document the caller may not see, and a label
// removed by SetAccess or Upsert stops matching for every search that
// starts afterwards.
func (x *Index) Search(ctx context.Context, q Query) ([]Hit, error) {
	if err := q.Validate(); err != nil {
		return nil, err
	}
	f, _ := q.filter(x.now())
	limit := q.Limit
	if limit == 0 {
		limit = 20
	}
	want := q.Offset + limit
	k := max(x.opts.Candidates, want)
	groups := queryGroups(q.Text)
	browse := strings.TrimSpace(q.Text) == ""

	mode := q.Mode
	vectors := x.embedder != nil || q.Vector != nil
	if mode == Auto {
		switch {
		case q.Sort == Newest || !vectors:
			mode = Keyword
		case browse:
			mode = Vector
		default:
			mode = Hybrid
		}
	}
	if (mode == Vector || mode == Hybrid) && !vectors {
		return nil, ErrNoVectors
	}
	if mode == Keyword && browse && q.Sort != Newest {
		return nil, invalid("keyword search without text")
	}

	var kw, vec []candidate
	if mode == Keyword || mode == Hybrid {
		if len(groups) > 0 || browse && q.Sort == Newest {
			var err error
			kw, err = x.store.keyword(ctx, f, keywordQuery{groups: groups, all: q.Match == All, newest: q.Sort == Newest, limit: k})
			if err != nil {
				return nil, errs.Wrap(err, "lore: keyword search")
			}
			kw = admitted(kw, f)
		}
	}
	if mode == Vector || mode == Hybrid {
		v := q.Vector
		if v == nil && !browse {
			vs, err := embed(ctx, x.embedder, []string{q.Text}, 1, x.opts.Dimensions)
			if err != nil {
				return nil, err
			}
			v = vs[0]
		} else if v != nil {
			u, ok := unit(v)
			if !ok {
				return nil, invalid("query vector is zero or not finite")
			}
			v = u
		}
		if v != nil {
			var err error
			vec, err = x.store.nearest(ctx, f, v, k)
			if err != nil {
				return nil, errs.Wrap(err, "lore: vector search")
			}
			vec = admitted(vec, f)
		}
	}

	hits := x.fuse(mode, kw, vec)
	if q.Offset >= len(hits) {
		return []Hit{}, nil
	}
	hits = hits[q.Offset:min(want, len(hits))]
	for i := range hits {
		hits[i].Snippet = snippet(hits[i].Text, groups, x.opts.SnippetRunes)
	}
	return hits, nil
}

// admitted drops candidates the filter rejects. The store has applied the
// filter already; this is a second check in Go.
func admitted(cs []candidate, f filter) []candidate {
	return slices.DeleteFunc(cs, func(c candidate) bool { return !f.admits(c.doc) })
}

func hitOf(c candidate) Hit {
	return Hit{Document: c.doc, Chunk: c.seq, Text: c.text, Start: c.start}
}

func (x *Index) fuse(mode Mode, kw, vec []candidate) []Hit {
	switch mode {
	case Keyword:
		hits := make([]Hit, len(kw))
		for i, c := range kw {
			hits[i] = hitOf(c)
			hits[i].Score, hits[i].KeywordRank = c.score, i+1
		}
		return hits
	case Vector:
		hits := make([]Hit, len(vec))
		for i, c := range vec {
			hits[i] = hitOf(c)
			hits[i].Score, hits[i].VectorRank, hits[i].Similarity = c.score, i+1, c.score
		}
		return hits
	}
	k := float64(x.opts.RRFK)
	byKey := make(map[docKey]*Hit)
	var order []docKey
	for i, c := range kw {
		h := hitOf(c)
		h.KeywordRank = i + 1
		h.Score = 1 / (k + float64(i+1))
		byKey[c.key()] = &h
		order = append(order, c.key())
	}
	for i, c := range vec {
		h, ok := byKey[c.key()]
		if !ok {
			nh := hitOf(c)
			h = &nh
			byKey[c.key()] = h
			order = append(order, c.key())
		}
		h.VectorRank, h.Similarity = i+1, c.score
		h.Score += 1 / (k + float64(i+1))
	}
	hits := make([]Hit, len(order))
	for i, key := range order {
		hits[i] = *byKey[key]
	}
	slices.SortStableFunc(hits, func(a, b Hit) int {
		switch {
		case a.Score > b.Score:
			return -1
		case a.Score < b.Score:
			return 1
		}
		return b.Document.CreatedAt.Compare(a.Document.CreatedAt)
	})
	return hits
}
