package lore

import (
	"context"
	"math"
	"slices"
	"time"
	"uuid"

	"github.com/luminyra/errs"
)

// MemoryOptions configures a Memory.
type MemoryOptions struct {
	// Namespace holds the memories, for example "agents/42/memory".
	// Required.
	Namespace string
	// Principal is who remembers, for example "agent:42". It owns every
	// memory and is the identity Recall searches with. Required.
	Principal string
	// Access lists more labels that may see the memories, such as the
	// agent's human owner. Optional.
	Access []string
	// TTL makes memories expire after this long. Zero keeps them.
	TTL time.Duration
	// HalfLife is the age at which recency counts half, 7 days by default.
	HalfLife time.Duration
	// Recency is the share of the final score that comes from recency,
	// between 0 and 1, 0.3 by default. Negative means 0.
	Recency float64
}

// Memory is a small remember/recall layer for an agent over an Index: one
// namespace, owned by one principal, ranked by relevance blended with
// recency.
type Memory struct {
	idx  *Index
	opts MemoryOptions
}

// Memo is something to remember.
type Memo struct {
	// ID identifies the memory; empty generates a time-ordered UUID.
	// Remembering an existing ID replaces that memory.
	ID string
	// Text is the memory. Required.
	Text string
	// Metadata is stored with it.
	Metadata map[string]string
	// At is when it happened; zero means now.
	At time.Time
}

// Recollection is a remembered memo with its score.
type Recollection struct {
	ID       string
	Text     string
	Metadata map[string]string
	At       time.Time
	// Relevance is the search score scaled so the best hit is 1; Recency
	// is 0.5^(age/HalfLife); Score blends them and orders the results.
	Relevance, Recency, Score float64
}

// NewMemory returns a Memory over idx.
func NewMemory(idx *Index, opts MemoryOptions) (*Memory, error) {
	if idx == nil {
		return nil, invalid("nil Index")
	}
	if err := (Document{Namespace: opts.Namespace, ID: "x", Owner: opts.Principal, Access: opts.Access}).Validate(); err != nil {
		return nil, err
	}
	if opts.Principal == "" {
		return nil, invalid("MemoryOptions.Principal is empty")
	}
	if opts.TTL < 0 || opts.HalfLife < 0 || opts.Recency > 1 || math.IsNaN(opts.Recency) {
		return nil, invalid("memory option out of range")
	}
	if opts.HalfLife == 0 {
		opts.HalfLife = 7 * 24 * time.Hour
	}
	switch {
	case opts.Recency == 0:
		opts.Recency = 0.3
	case opts.Recency < 0:
		opts.Recency = 0
	}
	opts.Access = slices.Clone(opts.Access)
	return &Memory{idx: idx, opts: opts}, nil
}

// Remember stores memos and returns their IDs.
func (m *Memory) Remember(ctx context.Context, memos ...Memo) ([]string, error) {
	docs := make([]Document, len(memos))
	ids := make([]string, len(memos))
	now := m.idx.now()
	for i, memo := range memos {
		if memo.Text == "" {
			return nil, invalid("memo text is empty")
		}
		id := memo.ID
		if id == "" {
			id = uuid.NewV7().String()
		}
		d := Document{
			Namespace: m.opts.Namespace, ID: id, Owner: m.opts.Principal, Access: m.opts.Access,
			Text: memo.Text, Metadata: memo.Metadata, CreatedAt: memo.At,
		}
		if d.CreatedAt.IsZero() {
			d.CreatedAt = now
		}
		if m.opts.TTL > 0 {
			d.ExpiresAt = now.Add(m.opts.TTL)
		}
		docs[i], ids[i] = d, id
	}
	if err := m.idx.Upsert(ctx, docs...); err != nil {
		return nil, errs.Wrap(err, "lore: remember")
	}
	return ids, nil
}

// Recall returns up to limit memories that match query, as the principal
// sees them. Each search fetches three times as many hits as limit, then
// re-ranks them with recency. An empty query returns the newest memories.
func (m *Memory) Recall(ctx context.Context, query string, limit int) ([]Recollection, error) {
	if limit <= 0 || limit > MaxLimit/3 {
		return nil, invalid("recall limit out of range")
	}
	q := Query{
		Namespaces: []string{m.opts.Namespace},
		Principals: []string{m.opts.Principal},
		Text:       query,
		Limit:      3 * limit,
	}
	if query == "" {
		q.Sort, q.Limit = Newest, limit
	}
	hits, err := m.idx.Search(ctx, q)
	if err != nil {
		return nil, errs.Wrap(err, "lore: recall")
	}
	now := m.idx.now()
	top := 0.0
	for _, h := range hits {
		top = max(top, h.Score)
	}
	out := make([]Recollection, len(hits))
	for i, h := range hits {
		r := Recollection{ID: h.Document.ID, Text: h.Text, Metadata: h.Document.Metadata, At: h.Document.CreatedAt, Relevance: 1}
		if top > 0 {
			r.Relevance = h.Score / top
		}
		age := max(now.Sub(h.Document.CreatedAt), 0)
		r.Recency = math.Exp2(-float64(age) / float64(m.opts.HalfLife))
		r.Score = (1-m.opts.Recency)*r.Relevance + m.opts.Recency*r.Recency
		out[i] = r
	}
	slices.SortStableFunc(out, func(a, b Recollection) int {
		switch {
		case a.Score > b.Score:
			return -1
		case a.Score < b.Score:
			return 1
		}
		return b.At.Compare(a.At)
	})
	return out[:min(limit, len(out))], nil
}

// Forget deletes memories by ID and reports how many existed.
func (m *Memory) Forget(ctx context.Context, ids ...string) (int, error) {
	return m.idx.Delete(ctx, m.opts.Namespace, ids...)
}

// Clear deletes every memory in the namespace.
func (m *Memory) Clear(ctx context.Context) (int, error) {
	return m.idx.DeleteScope(ctx, Scope{Namespace: m.opts.Namespace})
}
