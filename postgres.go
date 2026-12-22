package lore

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/errs"
)

// VectorMode says how a PostgresStore keeps and searches vectors.
type VectorMode uint8

const (
	// VectorAuto uses pgvector when the extension is installed, or can be
	// created with PostgresOptions.CreateExtension, and VectorExact
	// otherwise. An existing table keeps the mode it was created with.
	VectorAuto VectorMode = iota
	// VectorPgvector stores vectors in a pgvector column and searches them
	// with pgvector's cosine distance, through an HNSW index when
	// PostgresOptions.Dimensions is set. CreateTables fails if the extension is
	// unavailable.
	VectorPgvector
	// VectorExact stores vectors as bytea and compares the query with every
	// visible vector in Go. It needs no extension and suits up to tens of
	// thousands of chunks per search.
	VectorExact
)

// String returns "auto", "pgvector" or "exact".
func (m VectorMode) String() string {
	switch m {
	case VectorAuto:
		return "auto"
	case VectorPgvector:
		return "pgvector"
	case VectorExact:
		return "exact"
	}
	return "VectorMode(" + strconv.Itoa(int(m)) + ")"
}

// PostgresOptions configures a PostgresStore.
type PostgresOptions struct {
	// Table is the prefix of the two tables, <Table>_documents and
	// <Table>_chunks, "lore" by default: up to 40 ASCII letters,
	// digits and underscores, without a schema.
	Table string
	// Vector selects how vectors are stored. See VectorMode.
	Vector VectorMode
	// Dimensions fixes the length of a pgvector column, which an HNSW index
	// requires. Zero leaves the column unsized and searches without an index.
	Dimensions int
	// CreateExtension lets CreateTables run CREATE EXTENSION vector when
	// the server offers pgvector but the database has not installed it. That
	// needs the CREATE privilege on the database.
	CreateExtension bool
}

// PostgresStore keeps documents in PostgreSQL through cask. Keyword search
// uses a tsvector of lore's own terms with a GIN index; vector search uses
// pgvector or an exact scan. Call CreateTables before use.
type PostgresStore struct {
	db        *cask.DB
	opts      PostgresOptions
	docs      string
	chunks    string
	mode      atomic.Uint32 // a VectorMode; VectorAuto until CreateTables succeeds
	iterative atomic.Bool   // pgvector 0.8 or later: iterative index scans
}

// NewPostgresStore returns a store on db, which must use the cask.Postgres
// dialect. It does not touch the database; call CreateTables.
func NewPostgresStore(db *cask.DB, opts PostgresOptions) (*PostgresStore, error) {
	if db == nil {
		return nil, invalid("nil cask.DB")
	}
	if !db.Dialect().Is(cask.Postgres) {
		return nil, invalid("PostgresStore needs the cask.Postgres dialect")
	}
	opts.Table = cmp.Or(opts.Table, "lore")
	switch schema, _, err := cask.SplitName(opts.Table, 40); {
	case err != nil:
		return nil, invalid("table: " + err.Error())
	case schema != "":
		return nil, invalid("table " + strconv.Quote(opts.Table) + " has a schema: use the connection's search_path")
	}
	// As PostgreSQL folds it, so that every spelling takes the same lock.
	opts.Table = strings.ToLower(opts.Table)
	if opts.Vector > VectorExact {
		return nil, invalid("unknown vector mode")
	}
	if opts.Dimensions < 0 || opts.Dimensions > 16000 {
		return nil, invalid("dimensions out of range")
	}
	return &PostgresStore{db: db, opts: opts, docs: opts.Table + "_documents", chunks: opts.Table + "_chunks"}, nil
}

// VectorMode returns the mode CreateTables settled on, or VectorAuto before it
// has run.
func (s *PostgresStore) VectorMode() VectorMode { return VectorMode(s.mode.Load()) }

// Schema returns the statements CreateTables runs for a mode, for review or for
// a migration tool. mode must be VectorPgvector or VectorExact.
func (s *PostgresStore) Schema(mode VectorMode) ([]string, error) {
	var column string
	switch mode {
	case VectorPgvector:
		column = "vector"
		if s.opts.Dimensions > 0 {
			column = fmt.Sprintf("vector(%d)", s.opts.Dimensions)
		}
	case VectorExact:
		column = "bytea"
	default:
		return nil, invalid("Schema needs VectorPgvector or VectorExact")
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS {docs} (
	namespace text NOT NULL,
	id text NOT NULL,
	owner text NOT NULL DEFAULT '',
	access text[] NOT NULL DEFAULT '{}',
	title text NOT NULL DEFAULT '',
	body text NOT NULL DEFAULT '',
	fields jsonb NOT NULL DEFAULT '{}',
	metadata jsonb NOT NULL DEFAULT '{}',
	content_hash text NOT NULL,
	created_at timestamptz NOT NULL,
	updated_at timestamptz NOT NULL,
	expires_at timestamptz,
	PRIMARY KEY (namespace, id)
)`,
		`CREATE INDEX IF NOT EXISTS {docs}_access ON {docs} USING gin (access)`,
		`CREATE INDEX IF NOT EXISTS {docs}_owner ON {docs} (owner, namespace)`,
		`CREATE INDEX IF NOT EXISTS {docs}_created ON {docs} (namespace, created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS {docs}_expires ON {docs} (expires_at) WHERE expires_at IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS {chunks} (
	namespace text NOT NULL,
	doc_id text NOT NULL,
	seq integer NOT NULL,
	start_byte integer NOT NULL,
	body text NOT NULL,
	terms tsvector NOT NULL,
	embedding ` + column + `,
	PRIMARY KEY (namespace, doc_id, seq),
	FOREIGN KEY (namespace, doc_id) REFERENCES {docs} (namespace, id) ON DELETE CASCADE
)`,
		`CREATE INDEX IF NOT EXISTS {chunks}_terms ON {chunks} USING gin (terms)`,
	}
	if mode == VectorPgvector && s.opts.Dimensions > 0 && s.opts.Dimensions <= 2000 {
		stmts = append(stmts, `CREATE INDEX IF NOT EXISTS {chunks}_embedding ON {chunks} USING hnsw (embedding vector_cosine_ops)`)
	}
	for i, stmt := range stmts {
		stmts[i] = s.sql(stmt)
	}
	return stmts, nil
}

func (s *PostgresStore) sql(q string) string {
	return strings.NewReplacer("{docs}", s.docs, "{chunks}", s.chunks).Replace(q)
}

// CreateTables creates the tables and indexes if they do not exist and
// settles the vector mode, so call it on every start, also when a migration
// tool has run the statements of Schema. It is safe to run concurrently
// from several instances.
func (s *PostgresStore) CreateTables(ctx context.Context) error {
	mode := s.opts.Vector
	column, err := s.embeddingType(ctx)
	if err != nil {
		return errs.Wrap(err, "lore: create tables")
	}
	switch {
	case column == "bytea":
		if mode == VectorPgvector {
			return invalid(s.chunks + " stores vectors as bytea, not pgvector")
		}
		mode = VectorExact
	case strings.HasPrefix(column, "vector"):
		if mode == VectorExact {
			return invalid(s.chunks + " stores vectors with pgvector")
		}
		if want := fmt.Sprintf("vector(%d)", s.opts.Dimensions); s.opts.Dimensions > 0 && column != want {
			return invalid(s.chunks + ".embedding is " + column + ", not " + want)
		}
		mode = VectorPgvector
	}
	version := ""
	if mode != VectorExact {
		version, err = s.extension(ctx, mode == VectorPgvector || s.opts.CreateExtension)
		_, create := errors.AsType[createError](err)
		switch {
		case err != nil && (mode == VectorPgvector || !create):
			return errs.Wrap(err, "lore: create tables: pgvector")
		case version == "":
			if mode == VectorPgvector {
				return errs.Wrap(ErrInvalid, "lore: create tables: pgvector is not installed")
			}
			mode = VectorExact
		default:
			mode = VectorPgvector
		}
	}
	stmts, _ := s.Schema(mode)
	err = s.db.Tx(ctx, func(ctx context.Context) error {
		if _, err := s.db.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext(@name))", cask.Args{"name": "lore:" + s.opts.Table}); err != nil {
			return err
		}
		for _, stmt := range stmts {
			if _, err := s.db.Exec(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return errs.Wrap(err, "lore: create tables")
	}
	s.iterative.Store(atLeast(version, 0, 8))
	s.mode.Store(uint32(mode))
	return nil
}

// embeddingType returns the type of the existing embedding column, or "".
func (s *PostgresStore) embeddingType(ctx context.Context) (string, error) {
	t, err := s.db.Get[string](ctx, `SELECT format_type(a.atttypid, a.atttypmod) FROM pg_attribute a
WHERE a.attrelid = to_regclass(@table) AND a.attname = 'embedding' AND NOT a.attisdropped`, cask.Args{"table": s.chunks})
	if errors.Is(err, cask.ErrNotFound) {
		return "", nil
	}
	return t, err
}

// createError reports that CREATE EXTENSION failed.
type createError struct{ err error }

func (e createError) Error() string { return "create extension vector: " + e.err.Error() }
func (e createError) Unwrap() error { return e.err }

// extension returns the installed pgvector version, installing it first if
// create is set. "" means it is not installed.
func (s *PostgresStore) extension(ctx context.Context, create bool) (string, error) {
	installed := func() (string, error) {
		v, err := s.db.Get[string](ctx, "SELECT extversion FROM pg_extension WHERE extname = 'vector'")
		if errors.Is(err, cask.ErrNotFound) {
			return "", nil
		}
		return v, err
	}
	v, err := installed()
	if err != nil || v != "" || !create {
		return v, err
	}
	if _, err := s.db.Exec(ctx, "CREATE EXTENSION IF NOT EXISTS vector"); err != nil {
		return "", createError{err}
	}
	return installed()
}

// atLeast reports whether a version such as "0.8.1" is at least major.minor.
func atLeast(version string, major, minor int) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return false
	}
	a, err1 := strconv.Atoi(parts[0])
	b, err2 := strconv.Atoi(parts[1])
	return err1 == nil && err2 == nil && (a > major || a == major && b >= minor)
}

func (s *PostgresStore) ready() (VectorMode, error) {
	m := s.VectorMode()
	if m == VectorAuto {
		return m, ErrNotMigrated
	}
	return m, nil
}

// docRow is a document as the queries select it.
type docRow struct {
	Namespace, ID, Owner, Access, Title, Fields, Metadata string
	CreatedAt, UpdatedAt                                  time.Time
	ExpiresAt                                             sql.NullTime
}

const docColumns = `d.namespace, d.id, d.owner, CAST(array_to_json(d.access) AS text) AS access, d.title,
	CAST(d.fields AS text) AS fields, CAST(d.metadata AS text) AS metadata, d.created_at, d.updated_at, d.expires_at`

func (r docRow) document() (Document, error) {
	d := Document{
		Namespace: r.Namespace, ID: r.ID, Owner: r.Owner, Title: r.Title,
		CreatedAt: r.CreatedAt.UTC(), UpdatedAt: r.UpdatedAt.UTC(),
	}
	if r.ExpiresAt.Valid {
		d.ExpiresAt = r.ExpiresAt.Time.UTC()
	}
	if err := json.Unmarshal([]byte(r.Access), &d.Access); err != nil {
		return d, err
	}
	if err := json.Unmarshal([]byte(r.Fields), &d.Fields); err != nil {
		return d, err
	}
	if err := json.Unmarshal([]byte(r.Metadata), &d.Metadata); err != nil {
		return d, err
	}
	return d.clone(), nil
}

type chunkHit struct {
	docRow
	Seq, StartByte int
	Body           string
	Score          float64
}

func (h chunkHit) candidate() (candidate, error) {
	d, err := h.document()
	return candidate{doc: d, seq: h.Seq, start: h.StartByte, text: h.Body, score: h.Score}, err
}

func candidates(rows []chunkHit) ([]candidate, error) {
	out := make([]candidate, 0, len(rows))
	for _, r := range rows {
		c, err := r.candidate()
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func jsonObject(m map[string]string) string {
	if len(m) == 0 {
		return "{}"
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// textArray formats a PostgreSQL text[] literal.
func textArray(items []string) string {
	ptrs := make([]*string, len(items))
	for i := range items {
		ptrs[i] = &items[i]
	}
	return nullableArray(ptrs)
}

// nullableArray formats a PostgreSQL text[] literal. A nil element is NULL.
func nullableArray(items []*string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, item := range items {
		if i > 0 {
			b.WriteByte(',')
		}
		if item == nil {
			b.WriteString("NULL")
			continue
		}
		b.WriteByte('"')
		for _, c := range []byte(*item) {
			if c == '"' || c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

func intArray(items []int) string {
	parts := make([]string, len(items))
	for i, n := range items {
		parts[i] = strconv.Itoa(n)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// quoteLexeme quotes a term for tsvector and tsquery input.
func quoteLexeme(term string) string {
	r := strings.NewReplacer(`'`, `''`, `\`, `\\`)
	return "'" + r.Replace(term) + "'"
}

// tsvector formats a chunk's terms as tsvector input, with weights.
func tsvector(terms map[string][]posting) string {
	keys := make([]string, 0, len(terms))
	for k := range terms {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(quoteLexeme(k))
		for j, p := range terms[k] {
			if j == 0 {
				b.WriteByte(':')
			} else {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Itoa(p.pos))
			if p.weight != 'D' {
				b.WriteByte(p.weight)
			}
		}
	}
	return b.String()
}

// tsquery formats query groups: phrases joined by AND or OR.
func tsquery(groups []group, all bool) string {
	op := " | "
	if all {
		op = " & "
	}
	parts := make([]string, len(groups))
	for i, g := range groups {
		terms := make([]string, len(g))
		for j, t := range g {
			terms[j] = quoteLexeme(t)
		}
		parts[i] = "(" + strings.Join(terms, " <-> ") + ")"
	}
	return strings.Join(parts, op)
}

func nullTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func (s *PostgresStore) write(ctx context.Context, w writeOp) error {
	mode, err := s.ready()
	if err != nil {
		return err
	}
	d := w.doc
	seqs := make([]int, len(w.chunks))
	starts := make([]int, len(w.chunks))
	bodies := make([]string, len(w.chunks))
	terms := make([]string, len(w.chunks))
	vectors := make([]*string, len(w.chunks))
	for i, c := range w.chunks {
		seqs[i], starts[i], bodies[i], terms[i] = c.seq, c.start, c.text, tsvector(c.terms)
		if c.vector != nil {
			v := hex.EncodeToString(encodeVector(c.vector))
			if mode == VectorPgvector {
				v = vectorLiteral(c.vector)
			}
			vectors[i] = &v
		}
	}
	vec := "decode(u.vec, 'hex')"
	if mode == VectorPgvector {
		vec = "CAST(u.vec AS vector)"
	}
	return s.db.Tx(ctx, func(ctx context.Context) error {
		_, err := s.db.Exec(ctx, s.sql(`INSERT INTO {docs} (namespace, id, owner, access, title, body, fields, metadata,
	content_hash, created_at, updated_at, expires_at)
VALUES (@ns, @id, @owner, CAST(@access AS text[]), @title, @body, CAST(@fields AS jsonb), CAST(@metadata AS jsonb),
	@hash, COALESCE(CAST(@created AS timestamptz), @now), @now, @expires)
ON CONFLICT (namespace, id) DO UPDATE SET owner = EXCLUDED.owner, access = EXCLUDED.access,
	title = EXCLUDED.title, body = EXCLUDED.body, fields = EXCLUDED.fields, metadata = EXCLUDED.metadata,
	content_hash = EXCLUDED.content_hash, updated_at = EXCLUDED.updated_at, expires_at = EXCLUDED.expires_at,
	created_at = COALESCE(CAST(@created AS timestamptz), {docs}.created_at)`), cask.Args{
			"ns": d.Namespace, "id": d.ID, "owner": d.Owner, "access": textArray(d.Access),
			"title": d.Title, "body": d.Text, "fields": jsonObject(d.Fields), "metadata": jsonObject(d.Metadata),
			"hash": w.hash, "created": nullTime(d.CreatedAt), "now": w.now, "expires": nullTime(d.ExpiresAt),
		})
		if err != nil {
			return err
		}
		args := cask.Args{"ns": d.Namespace, "id": d.ID}
		if _, err := s.db.Exec(ctx, s.sql("DELETE FROM {chunks} WHERE namespace = @ns AND doc_id = @id"), args); err != nil {
			return err
		}
		args["seqs"], args["starts"], args["bodies"] = intArray(seqs), intArray(starts), textArray(bodies)
		args["terms"], args["vectors"] = textArray(terms), nullableArray(vectors)
		_, err = s.db.Exec(ctx, s.sql(`INSERT INTO {chunks} (namespace, doc_id, seq, start_byte, body, terms, embedding)
SELECT @ns, @id, u.seq, u.start_byte, u.body, CAST(u.terms AS tsvector), `+vec+`
FROM unnest(CAST(@seqs AS integer[]), CAST(@starts AS integer[]), CAST(@bodies AS text[]),
	CAST(@terms AS text[]), CAST(@vectors AS text[])) AS u(seq, start_byte, body, terms, vec)`), args)
		return err
	})
}

func (s *PostgresStore) touch(ctx context.Context, d Document, hash string, now time.Time) (bool, error) {
	if _, err := s.ready(); err != nil {
		return false, err
	}
	res, err := s.db.Exec(ctx, s.sql(`UPDATE {docs} SET owner = @owner, access = CAST(@access AS text[]),
	metadata = CAST(@metadata AS jsonb), expires_at = @expires, updated_at = @now,
	created_at = COALESCE(CAST(@created AS timestamptz), created_at)
WHERE namespace = @ns AND id = @id AND content_hash = @hash`), cask.Args{
		"ns": d.Namespace, "id": d.ID, "owner": d.Owner, "access": textArray(d.Access),
		"metadata": jsonObject(d.Metadata), "expires": nullTime(d.ExpiresAt), "now": now,
		"created": nullTime(d.CreatedAt), "hash": hash,
	})
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *PostgresStore) remove(ctx context.Context, namespace string, ids []string) (int, error) {
	if _, err := s.ready(); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(ctx, s.sql("DELETE FROM {docs} WHERE namespace = @ns AND id = ANY(CAST(@ids AS text[]))"),
		cask.Args{"ns": namespace, "ids": textArray(ids)})
	return affected(res, err)
}

func affected(res sql.Result, err error) (int, error) {
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

func (s *PostgresStore) removeScope(ctx context.Context, sc Scope) (int, error) {
	if _, err := s.ready(); err != nil {
		return 0, err
	}
	var conds []string
	args := cask.Args{}
	if sc.Namespace != "" {
		exact, prefix, _ := splitPattern(sc.Namespace)
		if exact != "" {
			conds, args["ns"] = append(conds, "namespace = @ns"), exact
		} else {
			conds, args["prefix"] = append(conds, "starts_with(namespace, @prefix)"), prefix
		}
	}
	if sc.Owner != "" {
		conds, args["owner"] = append(conds, "owner = @owner"), sc.Owner
	}
	res, err := s.db.Exec(ctx, s.sql("DELETE FROM {docs} WHERE "+strings.Join(conds, " AND ")), args)
	return affected(res, err)
}

func (s *PostgresStore) setAccess(ctx context.Context, namespace, id string, access []string, now time.Time) error {
	if _, err := s.ready(); err != nil {
		return err
	}
	res, err := s.db.Exec(ctx, s.sql("UPDATE {docs} SET access = CAST(@access AS text[]), updated_at = @now WHERE namespace = @ns AND id = @id"),
		cask.Args{"ns": namespace, "id": id, "access": textArray(access), "now": now})
	n, err := affected(res, err)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

func (s *PostgresStore) purge(ctx context.Context, now time.Time) (int, error) {
	if _, err := s.ready(); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(ctx, s.sql("DELETE FROM {docs} WHERE expires_at <= @now"), cask.Args{"now": now})
	return affected(res, err)
}

// likeEscaper escapes the wildcards of a LIKE pattern.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// where renders a filter as SQL conditions on the documents alias d. The
// visibility condition is always present.
func (s *PostgresStore) where(f filter, args cask.Args) string {
	args["labels"] = textArray(append(slices.Clone(f.principals), Public))
	args["principals"] = textArray(f.principals)
	args["now"] = f.now
	conds := []string{
		"(d.access && CAST(@labels AS text[]) OR d.owner <> '' AND d.owner = ANY(CAST(@principals AS text[])))",
		"(d.expires_at IS NULL OR d.expires_at > @now)",
	}
	var ns []string
	if len(f.ns.exact) > 0 {
		ns, args["ns"] = append(ns, "d.namespace = ANY(CAST(@ns AS text[]))"), textArray(f.ns.exact)
	}
	for i, prefix := range f.ns.prefixes {
		// The planner estimates LIKE from the column's statistics when it
		// knows the pattern (see read), and starts_with never.
		name := "prefix" + strconv.Itoa(i)
		ns, args[name] = append(ns, "d.namespace LIKE @"+name), likeEscaper.Replace(prefix)+"%"
	}
	conds = append(conds, "("+strings.Join(ns, " OR ")+")")
	if f.owner != "" {
		conds, args["owner"] = append(conds, "d.owner = @owner"), f.owner
	}
	if !f.after.IsZero() {
		conds, args["after"] = append(conds, "d.created_at >= @after"), f.after
	}
	if !f.before.IsZero() {
		conds, args["before"] = append(conds, "d.created_at < @before"), f.before
	}
	if len(f.metadata) > 0 {
		conds, args["metadata"] = append(conds, "d.metadata @> CAST(@metadata AS jsonb)"), jsonObject(f.metadata)
	}
	return strings.Join(conds, " AND ")
}

func (s *PostgresStore) get(ctx context.Context, namespace, id string, f filter) (Document, error) {
	if _, err := s.ready(); err != nil {
		return Document{}, err
	}
	args := cask.Args{"id": id}
	type row struct {
		docRow
		Body string
	}
	r, err := s.db.Get[row](ctx, s.sql("SELECT "+docColumns+", d.body FROM {docs} d WHERE d.id = @id AND "+s.where(f, args)), args)
	if errors.Is(err, cask.ErrNotFound) {
		return Document{}, ErrNotFound
	}
	if err != nil {
		return Document{}, err
	}
	d, err := r.document()
	d.Text = r.Body
	return d, err
}

func (s *PostgresStore) keyword(ctx context.Context, f filter, q keywordQuery) ([]candidate, error) {
	if _, err := s.ready(); err != nil {
		return nil, err
	}
	args := cask.Args{"limit": q.limit}
	where := s.where(f, args)
	var query string
	if len(q.groups) == 0 {
		query = "SELECT " + docColumns + `, c.seq, c.start_byte, c.body, CAST(0 AS float8) AS score
FROM {docs} d JOIN {chunks} c ON c.namespace = d.namespace AND c.doc_id = d.id AND c.seq = 0
WHERE ` + where + `
ORDER BY d.created_at DESC, d.namespace, d.id LIMIT @limit`
	} else {
		args["query"] = tsquery(q.groups, q.all)
		order := "score DESC, created_at DESC, namespace, id"
		if q.newest {
			order = "created_at DESC, namespace, id"
		}
		query = `SELECT namespace, id, owner, access, title, fields, metadata, created_at, updated_at, expires_at,
	seq, start_byte, body, score
FROM (
	SELECT ` + docColumns + `, c.seq, c.start_byte, c.body, CAST(ts_rank(c.terms, q.q, 1) AS float8) AS score,
		row_number() OVER (PARTITION BY c.namespace, c.doc_id ORDER BY ts_rank(c.terms, q.q, 1) DESC, c.seq) AS rn
	FROM (SELECT CAST(@query AS tsquery) AS q) AS q
	JOIN {chunks} c ON c.terms @@ q.q
	JOIN {docs} d ON d.namespace = c.namespace AND d.id = c.doc_id
	WHERE ` + where + `
) AS best
WHERE rn = 1
ORDER BY ` + order + ` LIMIT @limit`
	}
	var rows []chunkHit
	list := func(ctx context.Context) (err error) {
		rows, err = s.db.List[chunkHit](ctx, s.sql(query), args)
		return err
	}
	err := s.read(ctx, list)
	if errors.Is(err, cask.ErrReadOnly) {
		err = list(ctx) // cask runs no transactions on a replica
	}
	if err != nil {
		return nil, err
	}
	return candidates(rows)
}

func (s *PostgresStore) nearest(ctx context.Context, f filter, vec []float32, k int) ([]candidate, error) {
	mode, err := s.ready()
	if err != nil {
		return nil, err
	}
	if mode == VectorPgvector {
		return s.nearestPgvector(ctx, f, vec, k)
	}
	return s.nearestExact(ctx, f, vec, k)
}

// read runs fn in a read-only repeatable-read transaction, or in the
// transaction ctx already carries. Its statements are planned for their
// arguments: the generic plan PostgreSQL may otherwise reuse for a prepared
// statement guesses how common the terms and namespaces are, and can read
// twenty times the pages.
func (s *PostgresStore) read(ctx context.Context, fn func(context.Context) error) error {
	planned := func(ctx context.Context) error {
		if _, err := s.db.Exec(ctx, "SET LOCAL plan_cache_mode = force_custom_plan"); err != nil {
			return err
		}
		return fn(ctx)
	}
	if s.db.TxOf(ctx) != nil {
		return s.db.Tx(ctx, planned)
	}
	return s.db.TxWith(ctx, sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, planned)
}

func (s *PostgresStore) nearestPgvector(ctx context.Context, f filter, vec []float32, k int) ([]candidate, error) {
	args := cask.Args{"vec": vectorLiteral(vec), "k": 4 * k}
	query := s.sql("SELECT " + docColumns + `, c.seq, c.start_byte, c.body,
	1 - (c.embedding <=> CAST(@vec AS vector)) AS score
FROM {chunks} c JOIN {docs} d ON d.namespace = c.namespace AND d.id = c.doc_id
WHERE c.embedding IS NOT NULL AND ` + s.where(f, args) + `
ORDER BY c.embedding <=> CAST(@vec AS vector) LIMIT @k`)
	var rows []chunkHit
	err := s.read(ctx, func(ctx context.Context) error {
		if s.iterative.Load() {
			if _, err := s.db.Exec(ctx, "SET LOCAL hnsw.iterative_scan = relaxed_order"); err != nil {
				return err
			}
		}
		var err error
		rows, err = s.db.List[chunkHit](ctx, query, args)
		return err
	})
	if err != nil {
		return nil, err
	}
	cands, err := candidates(rows)
	if err != nil {
		return nil, err
	}
	return bestPerDocument(cands, k), nil
}

func (s *PostgresStore) nearestExact(ctx context.Context, f filter, vec []float32, k int) ([]candidate, error) {
	type vecRow struct {
		Namespace, DocID string
		Seq              int
		Embedding        []byte
	}
	type best struct {
		seq   int
		score float64
	}
	var rows []chunkHit
	scores := make(map[docKey]best)
	err := s.read(ctx, func(ctx context.Context) error {
		clear(scores)
		args := cask.Args{}
		query := s.sql(`SELECT c.namespace, c.doc_id, c.seq, c.embedding
FROM {chunks} c JOIN {docs} d ON d.namespace = c.namespace AND d.id = c.doc_id
WHERE c.embedding IS NOT NULL AND ` + s.where(f, args))
		for r, err := range s.db.All[vecRow](ctx, query, args) {
			if err != nil {
				return err
			}
			if len(r.Embedding) != 4*len(vec) {
				continue
			}
			score := dot(vec, decodeVector(r.Embedding))
			key := docKey{r.Namespace, r.DocID}
			if b, ok := scores[key]; !ok || score > b.score || score == b.score && r.Seq < b.seq {
				scores[key] = best{r.Seq, score}
			}
		}
		if len(scores) == 0 {
			rows = nil
			return nil
		}
		top := make([]candidate, 0, len(scores))
		for key, b := range scores {
			top = append(top, candidate{doc: Document{Namespace: key.namespace, ID: key.id}, seq: b.seq, score: b.score})
		}
		sortCandidates(top)
		var nss, ids []string
		var seqs []int
		for _, c := range top[:min(k, len(top))] {
			nss, ids, seqs = append(nss, c.doc.Namespace), append(ids, c.doc.ID), append(seqs, c.seq)
		}
		args = cask.Args{"kns": textArray(nss), "kids": textArray(ids), "kseqs": intArray(seqs)}
		var err error
		rows, err = s.db.List[chunkHit](ctx, s.sql("SELECT "+docColumns+`, c.seq, c.start_byte, c.body, CAST(0 AS float8) AS score
FROM unnest(CAST(@kns AS text[]), CAST(@kids AS text[]), CAST(@kseqs AS integer[])) AS k(namespace, doc_id, seq)
JOIN {chunks} c ON c.namespace = k.namespace AND c.doc_id = k.doc_id AND c.seq = k.seq
JOIN {docs} d ON d.namespace = c.namespace AND d.id = c.doc_id
WHERE `+s.where(f, args)), args)
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].Score = scores[docKey{rows[i].Namespace, rows[i].ID}].score
	}
	cands, err := candidates(rows)
	if err != nil {
		return nil, err
	}
	return bestPerDocument(cands, k), nil
}
