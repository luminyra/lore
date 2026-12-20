package lore

import (
	"context"
	"slices"
	"time"

	"github.com/luminyra/errs"
)

// Options configures an Index.
type Options struct {
	// Store keeps the documents. Required.
	Store Store
	// Embedder turns chunks and queries into vectors. Without one, only
	// keyword search is available, unless a query brings its own vector.
	Embedder Embedder
	// EmbedderID names the embedding model, such as "text-embedding-3-small".
	// Changing it makes the next Upsert of each document embed it again.
	EmbedderID string
	// Dimensions is the length of every vector, checked on each embedding.
	// Zero accepts the length of the first vector of each batch.
	Dimensions int
	// EmbedBatch is how many texts one Embed call receives, 64 by default.
	EmbedBatch int
	// Chunker splits long texts. Changing it makes the next Upsert of each
	// document split it again.
	Chunker Chunker
	// SnippetRunes is the longest snippet in runes, 200 by default.
	SnippetRunes int
	// Candidates is how many documents each retriever returns before
	// fusion, at least Offset+Limit, 100 by default.
	Candidates int
	// RRFK is the constant k of reciprocal rank fusion, 60 by default.
	RRFK int
	// Now returns the current time. Nil uses time.Now.
	Now func() time.Time
}

// Index searches documents in a Store. It chunks and tokenizes texts, calls
// the Embedder, fuses keyword and vector results and builds snippets. It is
// safe for concurrent use.
type Index struct {
	store    Store
	embedder Embedder
	opts     Options
}

// New returns an Index over opts.Store.
func New(opts Options) (*Index, error) {
	if opts.Store == nil {
		return nil, invalid("Options.Store is nil")
	}
	if opts.Dimensions < 0 || opts.EmbedBatch < 0 || opts.SnippetRunes < 0 || opts.Candidates < 0 || opts.RRFK < 0 {
		return nil, invalid("negative option")
	}
	if opts.EmbedBatch == 0 {
		opts.EmbedBatch = 64
	}
	if opts.SnippetRunes == 0 {
		opts.SnippetRunes = 200
	}
	if opts.Candidates == 0 {
		opts.Candidates = 100
	}
	if opts.RRFK == 0 {
		opts.RRFK = 60
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Index{store: opts.Store, embedder: opts.Embedder, opts: opts}, nil
}

func (x *Index) now() time.Time { return x.opts.Now().UTC().Truncate(time.Microsecond) }

// Upsert stores documents, replacing any with the same namespace and ID.
// Each document is written atomically: a concurrent search sees either the
// old or the new version. When only Owner, Access, Metadata, CreatedAt or
// ExpiresAt changed, the text is not chunked or embedded again. All documents
// are validated before any is written; embedding happens before writing, so
// an Embedder error leaves the stored documents as they were. The documents
// are then written one after another, and a store error leaves the earlier
// ones written; on PostgreSQL, call Upsert inside a cask transaction to make
// a batch atomic.
func (x *Index) Upsert(ctx context.Context, docs ...Document) error {
	for _, d := range docs {
		if err := d.Validate(); err != nil {
			return err
		}
	}
	now := x.now()
	type pending struct {
		doc    Document
		hash   string
		chunks []chunkRow
		first  int // index of the doc's first text in texts
	}
	var work []pending
	var texts []string
	for _, d := range docs {
		d = d.clone()
		d.CreatedAt = normTime(d.CreatedAt)
		d.ExpiresAt = normTime(d.ExpiresAt)
		hash := contentHash(d, x.opts.Chunker, x.embedderID())
		done, err := x.store.touch(ctx, d, hash, now)
		if err != nil {
			return errs.Wrap(err, "lore: upsert")
		}
		if done {
			continue
		}
		p := pending{doc: d, hash: hash, first: len(texts)}
		for i, c := range x.chunks(d.Text) {
			p.chunks = append(p.chunks, chunkRow{seq: i, start: c.Start, text: c.Text, terms: chunkTerms(d.Title, d.Fields, c.Text)})
			if x.embedder != nil {
				texts = append(texts, embedInput(d.Title, c.Text))
			}
		}
		work = append(work, p)
	}
	var vecs [][]float32
	if len(texts) > 0 {
		var err error
		if vecs, err = embed(ctx, x.embedder, texts, x.opts.EmbedBatch, x.opts.Dimensions); err != nil {
			return err
		}
	}
	for _, p := range work {
		if vecs != nil {
			for i := range p.chunks {
				p.chunks[i].vector = vecs[p.first+i]
			}
		}
		if err := x.store.write(ctx, writeOp{doc: p.doc, hash: p.hash, chunks: p.chunks, now: now}); err != nil {
			return errs.Wrap(err, "lore: upsert")
		}
	}
	return nil
}

func (x *Index) embedderID() string {
	if x.embedder == nil {
		return ""
	}
	return "embedder:" + x.opts.EmbedderID
}

// chunks splits text, giving a text without chunks one empty chunk so that
// its title and fields stay searchable.
func (x *Index) chunks(text string) []Chunk {
	cs := x.opts.Chunker.Split(text)
	if len(cs) == 0 {
		cs = []Chunk{{}}
	}
	return cs
}

func embedInput(title, text string) string {
	switch {
	case title == "":
		return text
	case text == "":
		return title
	}
	return title + "\n\n" + text
}

func normTime(t time.Time) time.Time {
	if t.IsZero() {
		return t
	}
	return t.UTC().Truncate(time.Microsecond)
}

// Delete removes documents by ID and reports how many existed.
func (x *Index) Delete(ctx context.Context, namespace string, ids ...string) (int, error) {
	if err := checkKey("namespace", namespace, true); err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := checkKey("id", id, true); err != nil {
			return 0, err
		}
	}
	if len(ids) == 0 {
		return 0, nil
	}
	n, err := x.store.remove(ctx, namespace, slices.Compact(slices.Sorted(slices.Values(ids))))
	return n, errs.Wrap(err, "lore: delete")
}

// DeleteScope removes every document in a scope, such as a namespace, all
// namespaces under a prefix, or one owner's documents, and reports how many
// it removed.
func (x *Index) DeleteScope(ctx context.Context, s Scope) (int, error) {
	if err := s.Validate(); err != nil {
		return 0, err
	}
	n, err := x.store.removeScope(ctx, s)
	return n, errs.Wrap(err, "lore: delete scope")
}

// SetAccess replaces a document's access labels without touching its text,
// for example to share or unshare it. Searches that start after SetAccess
// returns use the new labels. It reports ErrNotFound if the document does not
// exist.
func (x *Index) SetAccess(ctx context.Context, namespace, id string, access []string) error {
	d := Document{Namespace: namespace, ID: id, Access: access}
	if err := d.Validate(); err != nil {
		return err
	}
	return errs.Wrap(x.store.setAccess(ctx, namespace, id, labels(access), x.now()), "lore: set access")
}

// Get returns a document, with its text, if a caller holding principals may
// see it. It reports ErrNotFound if the document does not exist, has
// expired, or is not visible.
func (x *Index) Get(ctx context.Context, namespace, id string, principals []string) (Document, error) {
	if err := checkKey("namespace", namespace, true); err != nil {
		return Document{}, err
	}
	if err := checkKey("id", id, true); err != nil {
		return Document{}, err
	}
	f := filter{ns: namespaces{exact: []string{namespace}}, principals: principals, now: x.now()}
	d, err := x.store.get(ctx, namespace, id, f)
	if err != nil {
		return Document{}, errs.Wrap(err, "lore: get")
	}
	if !f.admits(d) {
		return Document{}, errs.Wrap(ErrNotFound, "lore: get")
	}
	return d, nil
}

// Purge deletes expired documents and reports how many. Expired documents
// are invisible already; Purge reclaims their space. Run it periodically, for
// example from a tick job.
func (x *Index) Purge(ctx context.Context) (int, error) {
	n, err := x.store.purge(ctx, x.now())
	return n, errs.Wrap(err, "lore: purge")
}
