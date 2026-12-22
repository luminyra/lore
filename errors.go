package lore

import (
	"github.com/luminyra/errs"
)

var (
	// ErrInvalid reports an invalid document, query or option. The error
	// message names the field.
	ErrInvalid = errs.Sentinel("invalid input", errs.Code.Attr("LORE_INVALID"))
	// ErrNotFound reports that a document does not exist, has expired, or is
	// not visible to the caller. lore never tells these apart, so a caller
	// cannot learn that a document it may not see exists.
	ErrNotFound = errs.Sentinel("lore: document not found", errs.Code.Attr("LORE_NOT_FOUND"))
	// ErrEmbedding reports that the Embedder failed or returned unusable
	// vectors.
	ErrEmbedding = errs.Sentinel("embedding failed", errs.Code.Attr("LORE_EMBEDDING"))
	// ErrNoVectors reports a vector or hybrid search on an Index without an
	// Embedder and without a query vector.
	ErrNoVectors = errs.Sentinel("lore: vector search needs an embedder", errs.Code.Attr("LORE_NO_VECTORS"))
	// ErrNotMigrated reports a PostgresStore used before CreateTables succeeded.
	ErrNotMigrated = errs.Sentinel("lore: call PostgresStore.CreateTables first", errs.Code.Attr("LORE_NOT_MIGRATED"))
)

func invalid(msg string) error {
	return errs.Wrap(ErrInvalid, "lore: "+msg)
}
