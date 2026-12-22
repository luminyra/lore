package lore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/cask"
)

// pgScript answers the statements of CreateTables and of the store's methods.
type pgScript struct {
	column     string // existing embedding column type, "" for none
	version    string // installed pgvector version, "" for none
	createFail bool
	failOn     string // fail the first statement containing this
	affected   int64
	rows       func(q string, args map[string]driver.Value) fakeResult
}

func (p *pgScript) respond(q string, args map[string]driver.Value) fakeResult {
	if p.failOn != "" && strings.Contains(q, p.failOn) {
		return fakeResult{err: errFake}
	}
	one := func(v string) fakeResult {
		if v == "" {
			return fakeResult{cols: []string{"v"}}
		}
		return fakeResult{cols: []string{"v"}, rows: [][]driver.Value{{v}}}
	}
	switch {
	case strings.Contains(q, "format_type"):
		return one(p.column)
	case strings.Contains(q, "pg_extension"):
		return one(p.version)
	case strings.Contains(q, "CREATE EXTENSION"):
		if p.createFail {
			return fakeResult{err: errFake}
		}
		p.version = "0.8.1"
		return fakeResult{}
	}
	if p.rows != nil {
		if r := p.rows(q, args); r.cols != nil || r.err != nil {
			return r
		}
	}
	return fakeResult{affected: p.affected}
}

func migrated(t *testing.T, opts PostgresOptions, script *pgScript) (*PostgresStore, *fakeSQL) {
	t.Helper()
	db, f := newFakeDB(t, script.respond)
	s, err := NewPostgresStore(db, opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateTables(t.Context()); err != nil {
		t.Fatal(err)
	}
	return s, f
}

func TestNewPostgresStoreValidates(t *testing.T) {
	db, _ := newFakeDB(t, nil)
	pool := sql.OpenDB(&fakeSQL{})
	defer pool.Close()
	lite, err := cask.New(pool, cask.Config{Dialect: cask.SQLite})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		db   *cask.DB
		opts PostgresOptions
	}{
		"nil db":      {nil, PostgresOptions{}},
		"dialect":     {lite, PostgresOptions{}},
		"table":       {db, PostgresOptions{Table: "Bad-Name"}},
		"digit first": {db, PostgresOptions{Table: "1lore"}},
		"schema":      {db, PostgresOptions{Table: "app.lore"}},
		"long table":  {db, PostgresOptions{Table: strings.Repeat("a", 41)}},
		"mode":        {db, PostgresOptions{Vector: 9}},
		"dimensions":  {db, PostgresOptions{Dimensions: -1}},
	} {
		if _, err := NewPostgresStore(tc.db, tc.opts); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	s, err := NewPostgresStore(db, PostgresOptions{Table: "My_Lore2"}) // folded, as PostgreSQL does
	if err != nil || s.docs != "my_lore2_documents" || s.VectorMode() != VectorAuto {
		t.Fatal(s, err)
	}
}

func TestVectorModeString(t *testing.T) {
	for m, want := range map[VectorMode]string{VectorAuto: "auto", VectorPgvector: "pgvector", VectorExact: "exact", 7: "VectorMode(7)"} {
		if m.String() != want {
			t.Errorf("%d: %s", m, m.String())
		}
	}
}

func TestPostgresSchema(t *testing.T) {
	db, _ := newFakeDB(t, nil)
	sized, _ := NewPostgresStore(db, PostgresOptions{Dimensions: 3})
	stmts, err := sized.Schema(VectorPgvector)
	all := strings.Join(stmts, "\n")
	if err != nil || !has(all, "embedding vector(3)", "USING hnsw", "lore_chunks_terms", "ON DELETE CASCADE") {
		t.Fatal(all, err)
	}
	huge, _ := NewPostgresStore(db, PostgresOptions{Dimensions: 3072})
	stmts, _ = huge.Schema(VectorPgvector)
	if all := strings.Join(stmts, "\n"); strings.Contains(all, "hnsw") || !strings.Contains(all, "vector(3072)") {
		t.Fatal(all)
	}
	plain, _ := NewPostgresStore(db, PostgresOptions{})
	stmts, _ = plain.Schema(VectorPgvector)
	if all := strings.Join(stmts, "\n"); strings.Contains(all, "hnsw") || !strings.Contains(all, "embedding vector,") {
		t.Fatal(all)
	}
	stmts, _ = plain.Schema(VectorExact)
	if all := strings.Join(stmts, "\n"); !strings.Contains(all, "embedding bytea") {
		t.Fatal(all)
	}
	if _, err := plain.Schema(VectorAuto); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestPostgresCreateTables(t *testing.T) {
	cases := []struct {
		name      string
		opts      PostgresOptions
		script    pgScript
		want      VectorMode
		iterative bool
		err       error
	}{
		{"auto without pgvector", PostgresOptions{}, pgScript{}, VectorExact, false, nil},
		{"auto with pgvector", PostgresOptions{}, pgScript{version: "0.7.4"}, VectorPgvector, false, nil},
		{"auto creates", PostgresOptions{CreateExtension: true}, pgScript{}, VectorPgvector, true, nil},
		{"auto create fails", PostgresOptions{CreateExtension: true}, pgScript{createFail: true}, VectorExact, false, nil},
		{"pgvector create fails", PostgresOptions{Vector: VectorPgvector}, pgScript{createFail: true}, 0, false, errFake},
		{"exact ignores pgvector", PostgresOptions{Vector: VectorExact}, pgScript{version: "0.8.0"}, VectorExact, false, nil},
		{"existing bytea", PostgresOptions{}, pgScript{column: "bytea", version: "0.8.0"}, VectorExact, false, nil},
		{"existing bytea, want pgvector", PostgresOptions{Vector: VectorPgvector}, pgScript{column: "bytea"}, 0, false, ErrInvalid},
		{"existing vector", PostgresOptions{}, pgScript{column: "vector(3)", version: "0.8.1"}, VectorPgvector, true, nil},
		{"existing vector, want exact", PostgresOptions{Vector: VectorExact}, pgScript{column: "vector"}, 0, false, ErrInvalid},
		{"existing vector, other size", PostgresOptions{Dimensions: 4}, pgScript{column: "vector(3)"}, 0, false, ErrInvalid},
		{"column query fails", PostgresOptions{}, pgScript{failOn: "format_type"}, 0, false, errFake},
		{"extension query fails", PostgresOptions{}, pgScript{failOn: "pg_extension"}, 0, false, errFake},
		{"ddl fails", PostgresOptions{}, pgScript{failOn: "CREATE TABLE"}, 0, false, errFake},
		{"lock fails", PostgresOptions{}, pgScript{failOn: "pg_advisory_xact_lock"}, 0, false, errFake},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, f := newFakeDB(t, tc.script.respond)
			s, _ := NewPostgresStore(db, tc.opts)
			err := s.CreateTables(t.Context())
			if tc.err != nil {
				if !errors.Is(err, tc.err) || s.VectorMode() != VectorAuto {
					t.Fatal(err, s.VectorMode())
				}
				return
			}
			if err != nil || s.VectorMode() != tc.want || s.iterative.Load() != tc.iterative {
				t.Fatal(err, s.VectorMode(), s.iterative.Load())
			}
			if !has(strings.Join(f.statements(), "\n"), "pg_advisory_xact_lock", "CREATE TABLE IF NOT EXISTS lore_chunks") {
				t.Fatal(f.statements())
			}
		})
	}
}

func TestAtLeast(t *testing.T) {
	for v, want := range map[string]bool{"0.8.0": true, "0.10": true, "1.0.0": true, "0.7.4": false, "": false, "x.y": false, "0": false} {
		if atLeast(v, 0, 8) != want {
			t.Errorf("%q", v)
		}
	}
}

func TestPostgresNotMigrated(t *testing.T) {
	db, _ := newFakeDB(t, nil)
	s, _ := NewPostgresStore(db, PostgresOptions{})
	idx, _ := New(Options{Store: s})
	ctx := t.Context()
	checks := []error{
		idx.Upsert(ctx, Document{Namespace: "n", ID: "i"}),
		idx.SetAccess(ctx, "n", "i", nil),
		s.write(ctx, writeOp{}),
	}
	_, err := idx.Delete(ctx, "n", "i")
	checks = append(checks, err)
	_, err = idx.DeleteScope(ctx, Scope{Owner: "o"})
	checks = append(checks, err)
	_, err = idx.Get(ctx, "n", "i", nil)
	checks = append(checks, err)
	_, err = idx.Search(ctx, Query{Namespaces: []string{"n"}, Text: "x"})
	checks = append(checks, err)
	_, err = s.nearest(ctx, filter{}, []float32{1}, 1)
	checks = append(checks, err)
	_, err = idx.Purge(ctx)
	checks = append(checks, err)
	for i, err := range checks {
		if !errors.Is(err, ErrNotMigrated) {
			t.Errorf("%d: %v", i, err)
		}
	}
}

var hitColumns = []string{"namespace", "id", "owner", "access", "title", "fields", "metadata",
	"created_at", "updated_at", "expires_at", "seq", "start_byte", "body", "score"}

func hitRow(id, access, body string, score float64) []driver.Value {
	return []driver.Value{"n", id, "o", access, "T", `{"f":"v"}`, `{"x":"y"}`, contractNow, contractNow, nil, int64(0), int64(0), body, score}
}

func TestPostgresWritesAndReads(t *testing.T) {
	var insertArgs map[string]driver.Value
	var lastQuery string
	script := &pgScript{affected: 1}
	script.rows = func(q string, args map[string]driver.Value) fakeResult {
		if strings.Contains(q, "INSERT INTO lore_chunks") {
			insertArgs = args
		}
		if !strings.HasPrefix(q, "BEGIN") && !strings.HasPrefix(q, "COMMIT") {
			lastQuery = q
		}
		switch {
		case has(q, "d.body FROM lore_documents d"):
			return fakeResult{cols: append(hitColumns[:10:10], "body"), rows: [][]driver.Value{
				{"n", "i", "o", `["a"]`, "T", `{}`, `{"k":"v"}`, contractNow, contractNow, contractNow.Add(time.Hour), "text"}}}
		case has(q, "@@"), has(q, "c.seq = 0"):
			return fakeResult{cols: hitColumns, rows: [][]driver.Value{hitRow("i", `["a"]`, "the body text", 0.5)}}
		}
		return fakeResult{}
	}
	s, f := migrated(t, PostgresOptions{}, script)
	idx, _ := New(Options{Store: s, Embedder: &hashEmbedder{}, Now: func() time.Time { return contractNow }})
	ctx := t.Context()
	script.affected = 0 // the content hash differs: write everything

	err := idx.Upsert(ctx, Document{Namespace: "n", ID: "i", Access: []string{`a"b`, `c\d`}, Title: "Hi", Text: "it's text",
		Fields: map[string]string{"k": "v"}, ExpiresAt: contractNow.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Join(f.statements(), "\n")
	if !has(all, "UPDATE lore_documents SET owner", "INSERT INTO lore_documents", "DELETE FROM lore_chunks", "decode(u.vec, 'hex')") {
		t.Fatal(all)
	}
	if terms, _ := insertArgs["$6"].(string); !strings.Contains(terms, `'text':`) {
		t.Fatal(insertArgs)
	}
	script.affected = 1

	if n, err := idx.Delete(ctx, "n", "i", "j"); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	for _, sc := range []Scope{{Namespace: "n"}, {Namespace: "n/*", Owner: "o"}} {
		if n, err := idx.DeleteScope(ctx, sc); err != nil || n != 1 {
			t.Fatal(n, err)
		}
	}
	if !strings.Contains(lastQuery, "starts_with(namespace, $1) AND owner = $2") {
		t.Fatal(lastQuery)
	}
	if err := idx.SetAccess(ctx, "n", "i", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if n, err := idx.Purge(ctx); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	d, err := idx.Get(ctx, "n", "i", []string{"a"})
	if err != nil || d.Text != "text" || d.Metadata["k"] != "v" || d.ExpiresAt.IsZero() || d.Access[0] != "a" {
		t.Fatal(d, err)
	}

	q := Query{Namespaces: []string{"n", "p/*"}, Principals: []string{"a"}, Text: "body", Mode: Keyword,
		Owner: "o", Metadata: map[string]string{"x": "y"}, After: contractNow.Add(-time.Hour), Before: contractNow.Add(time.Hour)}
	hits, err := idx.Search(ctx, q)
	if err != nil || len(hits) != 1 || marked(hits[0].Snippet) != "the [body] text" || hits[0].Document.Fields["f"] != "v" {
		t.Fatal(hits, err)
	}
	if !has(lastQuery, "ts_rank", "d.namespace LIKE $", "d.owner = $", "d.created_at >= $", "d.created_at < $", "d.metadata @>", "ORDER BY score DESC") {
		t.Fatal(lastQuery)
	}
	q.Sort, q.Match = Newest, Any
	if _, err := idx.Search(ctx, q); err != nil || !strings.Contains(lastQuery, "ORDER BY created_at DESC") {
		t.Fatal(err, lastQuery)
	}
	q.Text = ""
	if hits, err := idx.Search(ctx, q); err != nil || len(hits) != 1 || !strings.Contains(lastQuery, "c.seq = 0") {
		t.Fatal(err, lastQuery)
	}

	// Rows affected 0: touch falls through, SetAccess reports not found.
	script.affected = 0
	if err := idx.SetAccess(ctx, "n", "i", nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestPostgresGetNotFound(t *testing.T) {
	s, _ := migrated(t, PostgresOptions{}, &pgScript{rows: func(q string, _ map[string]driver.Value) fakeResult {
		return fakeResult{cols: append(hitColumns[:10:10], "body")}
	}})
	idx, _ := New(Options{Store: s})
	if _, err := idx.Get(t.Context(), "n", "i", nil); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestPostgresBadJSON(t *testing.T) {
	for _, row := range [][]driver.Value{
		{"n", "i", "o", `[`, "T", `{}`, `{}`, contractNow, contractNow, nil, "b"},
		{"n", "i", "o", `[]`, "T", `{`, `{}`, contractNow, contractNow, nil, "b"},
		{"n", "i", "o", `[]`, "T", `{}`, `{`, contractNow, contractNow, nil, "b"},
	} {
		s, _ := migrated(t, PostgresOptions{}, &pgScript{rows: func(q string, _ map[string]driver.Value) fakeResult {
			if strings.Contains(q, "d.body") {
				return fakeResult{cols: append(hitColumns[:10:10], "body"), rows: [][]driver.Value{row}}
			}
			bad := append(append([]driver.Value{}, row[:10]...), int64(0), int64(0), "b", 1.0)
			return fakeResult{cols: hitColumns, rows: [][]driver.Value{bad}}
		}})
		idx, _ := New(Options{Store: s})
		if _, err := idx.Get(t.Context(), "n", "i", nil); err == nil {
			t.Fatal("bad JSON accepted")
		}
		if _, err := idx.Search(t.Context(), Query{Namespaces: []string{"n"}, Text: "b"}); err == nil {
			t.Fatal("bad JSON accepted")
		}
	}
}

func TestPostgresFailures(t *testing.T) {
	for _, stmt := range []string{"UPDATE lore_documents SET owner", "INSERT INTO lore_documents", "DELETE FROM lore_chunks",
		"INSERT INTO lore_chunks", "DELETE FROM lore_documents WHERE namespace = $1 AND id", "starts_with(namespace",
		"UPDATE lore_documents SET access", "expires_at <=", "d.body FROM", "ts_rank", "COMMIT"} {
		t.Run(stmt, func(t *testing.T) {
			script := &pgScript{}
			s, _ := migrated(t, PostgresOptions{}, script)
			script.failOn = stmt
			idx, _ := New(Options{Store: s})
			ctx := t.Context()
			var errsSeen []error
			errsSeen = append(errsSeen, idx.Upsert(ctx, Document{Namespace: "n", ID: "i"}))
			_, err := idx.Delete(ctx, "n", "i")
			errsSeen = append(errsSeen, err)
			_, err = idx.DeleteScope(ctx, Scope{Namespace: "n/*"})
			errsSeen = append(errsSeen, err)
			errsSeen = append(errsSeen, idx.SetAccess(ctx, "n", "i", nil))
			_, err = idx.Purge(ctx)
			errsSeen = append(errsSeen, err)
			_, err = idx.Get(ctx, "n", "i", nil)
			errsSeen = append(errsSeen, err)
			_, err = idx.Search(ctx, Query{Namespaces: []string{"n"}, Text: "x"})
			errsSeen = append(errsSeen, err)
			found := false
			for _, err := range errsSeen {
				found = found || errors.Is(err, errFake)
			}
			if !found {
				t.Fatal(errsSeen)
			}
		})
	}
}

func TestPostgresKeywordPlansForItsArguments(t *testing.T) {
	script := &pgScript{rows: func(string, map[string]driver.Value) fakeResult { return fakeResult{cols: hitColumns} }}
	s, f := migrated(t, PostgresOptions{}, script)
	idx, _ := New(Options{Store: s})
	q := Query{Namespaces: []string{"n/*"}, Text: "x"}
	const setting = "SET LOCAL plan_cache_mode = force_custom_plan"
	count := func() int { return strings.Count(strings.Join(f.statements(), "\n"), setting) }
	if _, err := idx.Search(t.Context(), q); err != nil || count() != 1 {
		t.Fatal(count(), err)
	}
	// A replica runs no transactions, so the search goes without the setting.
	if _, err := idx.Search(s.db.OnReplica(t.Context()), q); err != nil || count() != 1 {
		t.Fatal(count(), err)
	}
	script.failOn = setting
	if _, err := idx.Search(t.Context(), q); !errors.Is(err, errFake) {
		t.Fatal(err)
	}
}

func TestPostgresNearestExact(t *testing.T) {
	emb := &hashEmbedder{}
	vecs, _ := emb.Embed(t.Context(), []string{"alpha beta", "gamma"})
	a, _ := unit(vecs[0])
	g, _ := unit(vecs[1])
	var phase2 string
	script := &pgScript{rows: func(q string, args map[string]driver.Value) fakeResult {
		switch {
		case strings.Contains(q, "c.embedding\nFROM"):
			return fakeResult{cols: []string{"namespace", "doc_id", "seq", "embedding"}, rows: [][]driver.Value{
				{"n", "a", int64(0), encodeVector(a)},
				{"n", "a", int64(1), encodeVector(g)},
				{"n", "g", int64(0), encodeVector(g)},
				{"n", "bad", int64(0), []byte{1, 2, 3}},
			}}
		case strings.Contains(q, "unnest(CAST($1 AS text[])"):
			phase2 = args["$1"].(string) + args["$2"].(string) + args["$3"].(string)
			return fakeResult{cols: hitColumns, rows: [][]driver.Value{hitRow("a", `["p"]`, "alpha beta", 0), hitRow("g", `["p"]`, "gamma", 0)}}
		}
		return fakeResult{}
	}}
	s, f := migrated(t, PostgresOptions{Vector: VectorExact}, script)
	idx, _ := New(Options{Store: s, Embedder: emb})
	hits, err := idx.Search(t.Context(), Query{Namespaces: []string{"n"}, Principals: []string{"p"}, Text: "alpha beta", Mode: Vector, Limit: 1})
	if err != nil || len(hits) != 1 || hits[0].Document.ID != "a" || hits[0].Similarity < 0.99 {
		t.Fatal(hits, err)
	}
	if !strings.Contains(strings.Join(f.statements(), "\n"), "BEGIN") || !strings.Contains(phase2, `"a"`) {
		t.Fatal(phase2)
	}

	// Nothing visible: no second query.
	script.rows = func(string, map[string]driver.Value) fakeResult {
		return fakeResult{cols: []string{"namespace", "doc_id", "seq", "embedding"}}
	}
	if hits, err := idx.Search(t.Context(), Query{Namespaces: []string{"n"}, Text: "x", Mode: Vector}); err != nil || len(hits) != 0 {
		t.Fatal(hits, err)
	}
	// Failures in either phase.
	script.rows = nil
	for _, stmt := range []string{"c.embedding\nFROM", "BEGIN"} {
		script.failOn = stmt
		if _, err := idx.Search(t.Context(), Query{Namespaces: []string{"n"}, Text: "x", Mode: Vector}); !errors.Is(err, errFake) {
			t.Fatal(stmt, err)
		}
	}
	script.failOn = ""
	script.rows = func(q string, _ map[string]driver.Value) fakeResult {
		if strings.Contains(q, "c.embedding\nFROM") {
			return fakeResult{cols: []string{"namespace", "doc_id", "seq", "embedding"}, rows: [][]driver.Value{{"n", "a", int64(0), encodeVector(a)}}}
		}
		if strings.Contains(q, "unnest") {
			return fakeResult{cols: hitColumns, rows: [][]driver.Value{hitRow("a", `[`, "x", 0)}}
		}
		return fakeResult{}
	}
	if _, err := idx.Search(t.Context(), Query{Namespaces: []string{"n"}, Text: "x", Mode: Vector}); err == nil {
		t.Fatal("bad row accepted")
	}
}

func TestPostgresNearestPgvector(t *testing.T) {
	var vecArg string
	script := &pgScript{version: "0.8.1", rows: func(q string, args map[string]driver.Value) fakeResult {
		if strings.Contains(q, "<=>") {
			vecArg, _ = args["$1"].(string)
			return fakeResult{cols: hitColumns, rows: [][]driver.Value{
				hitRow("a", `["p"]`, "one", 0.9), hitRow("a", `["p"]`, "two", 0.95), hitRow("b", `["p"]`, "three", 0.5)}}
		}
		return fakeResult{}
	}}
	s, f := migrated(t, PostgresOptions{Dimensions: 128}, script)
	if s.VectorMode() != VectorPgvector {
		t.Fatal(s.VectorMode())
	}
	idx, _ := New(Options{Store: s, Embedder: &hashEmbedder{}})
	ctx := t.Context()
	if err := idx.Upsert(ctx, Document{Namespace: "n", ID: "a", Text: "one"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.statements(), "\n"), "CAST(u.vec AS vector)") {
		t.Fatal("no vector cast")
	}
	hits, err := idx.Search(ctx, Query{Namespaces: []string{"n"}, Principals: []string{"p"}, Text: "one", Mode: Vector})
	if err != nil || ids(hits) != "a,b" || hits[0].Text != "two" || !strings.HasPrefix(vecArg, "[") {
		t.Fatal(hits, err, vecArg)
	}
	if !strings.Contains(strings.Join(f.statements(), "\n"), "SET LOCAL hnsw.iterative_scan") {
		t.Fatal("no iterative scan")
	}
	// Inside a caller's transaction the store joins it.
	err = s.db.Tx(ctx, func(ctx context.Context) error {
		_, err := s.nearest(ctx, filter{ns: namespaces{exact: []string{"n"}}, now: contractNow}, []float32{1}, 3)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{"SET LOCAL", "<=>"} {
		script.failOn = stmt
		if _, err := idx.Search(ctx, Query{Namespaces: []string{"n"}, Text: "one", Mode: Vector}); !errors.Is(err, errFake) {
			t.Fatal(stmt, err)
		}
	}
	script.failOn = ""
	script.rows = func(q string, _ map[string]driver.Value) fakeResult {
		return fakeResult{cols: hitColumns, rows: [][]driver.Value{hitRow("a", `[`, "x", 0)}}
	}
	if _, err := idx.Search(ctx, Query{Namespaces: []string{"n"}, Text: "one", Mode: Vector}); err == nil {
		t.Fatal("bad row accepted")
	}
}

func TestPgLiterals(t *testing.T) {
	if got := textArray([]string{`a"b`, `c\d`, ""}); got != `{"a\"b","c\\d",""}` {
		t.Fatal(got)
	}
	x := "x"
	if got := nullableArray([]*string{nil, &x}); got != `{NULL,"x"}` {
		t.Fatal(got)
	}
	if got := intArray([]int{1, 22}); got != "{1,22}" {
		t.Fatal(got)
	}
	if got := quoteLexeme(`it's\`); got != `'it''s\\'` {
		t.Fatal(got)
	}
	terms := chunkTerms("Title", map[string]string{"a": "field"}, "body body")
	if got := tsvector(terms); got != "'body':131,132 'field':66B 'title':1A" {
		t.Fatal(got)
	}
	if got := tsquery([]group{{"a"}, {"b", "c"}}, true); got != "('a') & ('b' <-> 'c')" {
		t.Fatal(got)
	}
	if got := tsquery([]group{{"a"}, {"b"}}, false); got != "('a') | ('b')" {
		t.Fatal(got)
	}
	if jsonObject(nil) != "{}" || jsonObject(map[string]string{"a": "b"}) != `{"a":"b"}` {
		t.Fatal("json")
	}
	if nullTime(time.Time{}) != nil || nullTime(contractNow) == nil {
		t.Fatal("nullTime")
	}
	if vectorLiteral([]float32{1, 0.5}) != "[1,0.5]" {
		t.Fatal(vectorLiteral([]float32{1, 0.5}))
	}
}
