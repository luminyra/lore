// Package lore searches text and remembers things for agents: chat
// messages, documents and agent memory, with access control on every query.
//
// An [Index] chunks each [Document], tokenizes it with a dictionary-free
// tokenizer that handles English and other space-separated languages as well
// as Chinese, Japanese and Korean ([Tokenize]), optionally embeds the chunks
// with an [Embedder], and keeps everything in a [Store]: [NewPostgresStore]
// through github.com/luminyra/cask, or [NewMemStore] for tests. [Index.Search]
// runs keyword search, vector search, or both fused with reciprocal rank
// fusion, and returns highlighted snippets.
//
// Every [Query] carries the caller's principals. A document is visible only
// to its owner, to holders of one of its access labels, or to everyone when
// it carries [Public]. Visibility is checked in the same read that finds the
// candidates, so a hit or a snippet never comes from a document the caller
// may not see, and [Index.SetAccess] takes effect for the next query.
//
// [Memory] is a thin remember/recall layer for an agent's own namespace,
// blending relevance with recency.
package lore
