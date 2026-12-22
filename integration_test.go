//go:build integration

package lore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/cask"
)

var tableSeq atomic.Int64

func integrationDB(t *testing.T, env string) *cask.DB {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Skip("set " + env + " or run make integration")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close() })
	db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func pgFactory(env string, opts PostgresOptions, want VectorMode) storeFactory {
	return func(t *testing.T) Store {
		t.Helper()
		db := integrationDB(t, env)
		o := opts
		o.Table = fmt.Sprintf("lore_it_%d_%d", os.Getpid(), tableSeq.Add(1))
		s, err := NewPostgresStore(db, o)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.CreateTables(t.Context()); err != nil {
			t.Fatal(err)
		}
		if s.VectorMode() != want {
			t.Fatalf("mode %v, want %v", s.VectorMode(), want)
		}
		t.Cleanup(func() {
			ctx := context.Background()
			_, _ = db.Exec(ctx, "DROP TABLE IF EXISTS "+s.chunks+", "+s.docs)
		})
		return s
	}
}

func TestIntegrationPlainPostgres(t *testing.T) {
	t.Run("auto falls back to exact", func(t *testing.T) {
		runContract(t, pgFactory("POSTGRES_DSN", PostgresOptions{CreateExtension: true}, VectorExact))
	})
	t.Run("pgvector unavailable", func(t *testing.T) {
		db := integrationDB(t, "POSTGRES_DSN")
		s, _ := NewPostgresStore(db, PostgresOptions{Table: "lore_nopgv", Vector: VectorPgvector})
		if err := s.CreateTables(t.Context()); err == nil {
			t.Fatal("CreateTables succeeded without pgvector")
		}
	})
	t.Run("concurrent start", func(t *testing.T) {
		db := integrationDB(t, "POSTGRES_DSN")
		errc := make(chan error, 4)
		for range 4 {
			go func() {
				s, _ := NewPostgresStore(db, PostgresOptions{Table: "lore_conc"})
				errc <- s.CreateTables(t.Context())
			}()
		}
		for range 4 {
			if err := <-errc; err != nil {
				t.Fatal(err)
			}
		}
		_, _ = db.Exec(t.Context(), "DROP TABLE lore_conc_chunks, lore_conc_documents")
	})
}

func TestIntegrationPgvector(t *testing.T) {
	t.Run("hnsw", func(t *testing.T) {
		runContract(t, pgFactory("PGVECTOR_DSN", PostgresOptions{Vector: VectorPgvector, Dimensions: 128}, VectorPgvector))
	})
	t.Run("unsized auto", func(t *testing.T) {
		runContract(t, pgFactory("PGVECTOR_DSN", PostgresOptions{CreateExtension: true}, VectorPgvector))
	})
	t.Run("exact on pgvector server", func(t *testing.T) {
		runContract(t, pgFactory("PGVECTOR_DSN", PostgresOptions{Vector: VectorExact}, VectorExact))
	})
	t.Run("existing table keeps its mode", func(t *testing.T) {
		db := integrationDB(t, "PGVECTOR_DSN")
		ctx := t.Context()
		s, _ := NewPostgresStore(db, PostgresOptions{Table: "lore_keep", Vector: VectorExact})
		if err := s.CreateTables(ctx); err != nil {
			t.Fatal(err)
		}
		defer db.Exec(context.Background(), "DROP TABLE lore_keep_chunks, lore_keep_documents")
		auto, _ := NewPostgresStore(db, PostgresOptions{Table: "lore_keep"})
		if err := auto.CreateTables(ctx); err != nil || auto.VectorMode() != VectorExact {
			t.Fatal(auto.VectorMode(), err)
		}
		pgv, _ := NewPostgresStore(db, PostgresOptions{Table: "lore_keep", Vector: VectorPgvector})
		if err := pgv.CreateTables(ctx); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
		sized, _ := NewPostgresStore(db, PostgresOptions{Table: "lore_sized", Vector: VectorPgvector, Dimensions: 8})
		if err := sized.CreateTables(ctx); err != nil {
			t.Fatal(err)
		}
		defer db.Exec(context.Background(), "DROP TABLE lore_sized_chunks, lore_sized_documents")
		for _, o := range []PostgresOptions{{Table: "lore_sized", Vector: VectorExact}, {Table: "lore_sized", Dimensions: 16}} {
			other, _ := NewPostgresStore(db, o)
			if err := other.CreateTables(ctx); !errors.Is(err, ErrInvalid) {
				t.Fatal(o, err)
			}
		}
	})
	t.Run("hnsw index is used", func(t *testing.T) {
		db := integrationDB(t, "PGVECTOR_DSN")
		f := newFixture(t, pgFactory("PGVECTOR_DSN", PostgresOptions{Vector: VectorPgvector, Dimensions: 128}, VectorPgvector), true)
		s := f.store.(*PostgresStore)
		schema, _ := s.Schema(VectorPgvector)
		if !strings.Contains(strings.Join(schema, "\n"), "USING hnsw") {
			t.Fatal("no hnsw index in schema")
		}
		n, err := db.Get[int](t.Context(), "SELECT count(*) FROM pg_indexes WHERE indexname = @name", cask.Args{"name": s.chunks + "_embedding"})
		if err != nil || n != 1 {
			t.Fatal(n, err)
		}
	})
}
