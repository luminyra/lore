package lore

import (
	"context"
	"math"
	"sync"
	"time"
)

// MemStore keeps everything in memory. It is meant for tests, examples and
// small programs: every search scans the documents of the queried
// namespaces. It ranks keyword hits with BM25, computed over the chunks the
// caller may see, and finds vectors by exact cosine similarity. The zero
// value is not usable; call NewMemStore.
type MemStore struct {
	mu   sync.RWMutex
	docs map[docKey]*memDoc
}

type memDoc struct {
	doc    Document
	hash   string
	chunks []chunkRow
}

// NewMemStore returns an empty in-memory store.
func NewMemStore() *MemStore {
	return &MemStore{docs: make(map[docKey]*memDoc)}
}

// Len reports how many documents the store holds, including expired ones
// not yet purged.
func (s *MemStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.docs)
}

func (s *MemStore) write(ctx context.Context, w writeOp) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := docKey{w.doc.Namespace, w.doc.ID}
	d := w.doc
	if d.CreatedAt.IsZero() {
		d.CreatedAt = w.now
		if old, ok := s.docs[key]; ok {
			d.CreatedAt = old.doc.CreatedAt
		}
	}
	d.UpdatedAt = w.now
	s.docs[key] = &memDoc{doc: d, hash: w.hash, chunks: w.chunks}
	return nil
}

func (s *MemStore) touch(ctx context.Context, d Document, hash string, now time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.docs[docKey{d.Namespace, d.ID}]
	if !ok || m.hash != hash {
		return false, nil
	}
	nd := m.doc
	nd.Owner, nd.Access, nd.Metadata, nd.ExpiresAt, nd.UpdatedAt = d.Owner, d.Access, d.Metadata, d.ExpiresAt, now
	if !d.CreatedAt.IsZero() {
		nd.CreatedAt = d.CreatedAt
	}
	m.doc = nd
	return true, nil
}

func (s *MemStore) remove(ctx context.Context, namespace string, ids []string) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, id := range ids {
		key := docKey{namespace, id}
		if _, ok := s.docs[key]; ok {
			delete(s.docs, key)
			n++
		}
	}
	return n, nil
}

func (s *MemStore) removeScope(ctx context.Context, sc Scope) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var ns namespaces
	if sc.Namespace != "" {
		ns, _ = parseNamespaces([]string{sc.Namespace})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for key, m := range s.docs {
		if (sc.Namespace == "" || ns.match(key.namespace)) && (sc.Owner == "" || m.doc.Owner == sc.Owner) {
			delete(s.docs, key)
			n++
		}
	}
	return n, nil
}

func (s *MemStore) setAccess(ctx context.Context, namespace, id string, access []string, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.docs[docKey{namespace, id}]
	if !ok {
		return ErrNotFound
	}
	d := m.doc
	d.Access, d.UpdatedAt = access, now
	m.doc = d
	return nil
}

func (s *MemStore) get(ctx context.Context, namespace, id string, f filter) (Document, error) {
	if err := ctx.Err(); err != nil {
		return Document{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.docs[docKey{namespace, id}]
	if !ok || !f.admits(m.doc) {
		return Document{}, ErrNotFound
	}
	return m.doc.clone(), nil
}

func (s *MemStore) purge(ctx context.Context, now time.Time) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for key, m := range s.docs {
		if m.doc.expired(now) {
			delete(s.docs, key)
			n++
		}
	}
	return n, nil
}

// visibleDocs returns the documents f admits. The caller holds the read lock.
func (s *MemStore) visibleDocs(f filter) []*memDoc {
	var out []*memDoc
	for _, m := range s.docs {
		if f.admits(m.doc) {
			out = append(out, m)
		}
	}
	return out
}

func (m *memDoc) candidate(c chunkRow, score float64) candidate {
	d := m.doc.clone()
	d.Text = ""
	return candidate{doc: d, seq: c.seq, start: c.start, text: c.text, score: score}
}

// phraseCount counts the positions where the terms of g occur in order.
// The weight of the first term's occurrence weights the count.
func phraseCount(terms map[string][]posting, g group) float64 {
	var n float64
	for _, p := range terms[g[0]] {
		ok := true
		for k := 1; k < len(g) && ok; k++ {
			ok = false
			for _, q := range terms[g[k]] {
				if q.pos == p.pos+k {
					ok = true
					break
				}
			}
		}
		if ok {
			n += weightOf(p.weight)
		}
	}
	return n
}

func weightOf(w byte) float64 {
	switch w {
	case 'A':
		return 3
	case 'B':
		return 2
	}
	return 1
}

func (s *MemStore) keyword(ctx context.Context, f filter, q keywordQuery) ([]candidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	docs := s.visibleDocs(f)
	if len(q.groups) == 0 {
		out := make([]candidate, 0, len(docs))
		for _, m := range docs {
			out = append(out, m.candidate(m.chunks[0], 0))
		}
		sortNewest(out)
		return out[:min(len(out), q.limit)], nil
	}
	type scored struct {
		m  *memDoc
		c  chunkRow
		tf []float64
		dl float64
	}
	var all []scored
	df := make([]float64, len(q.groups))
	var total float64
	for _, m := range docs {
		for _, c := range m.chunks {
			sc := scored{m: m, c: c, tf: make([]float64, len(q.groups))}
			for _, ps := range c.terms {
				sc.dl += float64(len(ps))
			}
			total += sc.dl
			for i, g := range q.groups {
				sc.tf[i] = phraseCount(c.terms, g)
				if sc.tf[i] > 0 {
					df[i]++
				}
			}
			all = append(all, sc)
		}
	}
	n := float64(len(all))
	avg := total / max(n, 1)
	const k1, b = 1.2, 0.75
	var out []candidate
	for _, sc := range all {
		var score float64
		matched := 0
		for i, tf := range sc.tf {
			if tf == 0 {
				continue
			}
			matched++
			idf := math.Log(1 + (n-df[i]+0.5)/(df[i]+0.5))
			score += idf * tf * (k1 + 1) / (tf + k1*(1-b+b*sc.dl/max(avg, 1)))
		}
		if matched == 0 || q.all && matched < len(q.groups) {
			continue
		}
		out = append(out, sc.m.candidate(sc.c, score))
	}
	out = bestPerDocument(out, len(out))
	if q.newest {
		sortNewest(out)
	}
	return out[:min(len(out), q.limit)], nil
}

func (s *MemStore) nearest(ctx context.Context, f filter, vec []float32, k int) ([]candidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []candidate
	for _, m := range s.visibleDocs(f) {
		for _, c := range m.chunks {
			if len(c.vector) == len(vec) {
				out = append(out, m.candidate(c, dot(vec, c.vector)))
			}
		}
	}
	return bestPerDocument(out, k), nil
}
