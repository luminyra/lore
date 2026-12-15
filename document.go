package lore

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// Public is the access label that every caller holds. A document whose
// Access contains Public is visible to everyone, including callers that pass
// no principals.
const Public = "public"

// Limits on the identifying strings of a document.
const (
	MaxKeyBytes   = 256 // namespace, ID, owner, label, field and metadata keys
	MaxLabels     = 256 // access labels per document
	MaxTextBytes  = 4 << 20
	MaxValueBytes = 64 << 10 // one field or metadata value
)

// Document is a unit of searchable text.
type Document struct {
	// Namespace scopes the document, for example "app/tenant/collection".
	// Every query names the namespaces it searches. Namespaces are opaque;
	// only a query pattern ending in "/*" treats "/" specially.
	Namespace string
	// ID identifies the document within its namespace.
	ID string
	// Owner is the principal that owns the document. The owner always sees
	// it. Empty means no owner.
	Owner string
	// Access lists the principals and groups that may see the document,
	// such as "user:42", "group:7" or Public. A caller sees a document when
	// it holds one of these labels or is its owner.
	Access []string
	// Title is searched with the highest weight and is part of the text that
	// is embedded.
	Title string
	// Text is the body. Long texts are split into chunks.
	Text string
	// Fields are more searchable texts, such as an author's name, weighted
	// between the title and the body. They are not embedded or highlighted.
	Fields map[string]string
	// Metadata is stored and returned, and can be filtered on with
	// Query.Metadata, but is not searched.
	Metadata map[string]string
	// CreatedAt is when the content was made, for example when a message was
	// sent. It orders results by Newest, is filtered by Query.After and
	// Before, and weights recall. Zero means now on insert and keeps the
	// stored value on update.
	CreatedAt time.Time
	// UpdatedAt is set by the store on every write.
	UpdatedAt time.Time
	// ExpiresAt hides the document from every read after this instant, and
	// Index.Purge deletes it. Zero never expires.
	ExpiresAt time.Time
}

// Validate reports whether the document can be stored. Errors wrap
// [ErrInvalid].
func (d Document) Validate() error {
	if err := checkKey("namespace", d.Namespace, true); err != nil {
		return err
	}
	if strings.Contains(d.Namespace, "*") {
		return invalid("namespace contains *")
	}
	if err := checkKey("id", d.ID, true); err != nil {
		return err
	}
	if err := checkKey("owner", d.Owner, false); err != nil {
		return err
	}
	if len(d.Access) > MaxLabels {
		return invalid("too many access labels")
	}
	for _, l := range d.Access {
		if err := checkKey("access label", l, true); err != nil {
			return err
		}
	}
	if err := checkText("title", d.Title, MaxValueBytes); err != nil {
		return err
	}
	if err := checkText("text", d.Text, MaxTextBytes); err != nil {
		return err
	}
	for name, m := range map[string]map[string]string{"field": d.Fields, "metadata": d.Metadata} {
		for k, v := range m {
			if err := checkKey(name+" key", k, true); err != nil {
				return err
			}
			if err := checkText(name+" "+k, v, MaxValueBytes); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkKey(name, s string, required bool) error {
	switch {
	case s == "" && required:
		return invalid(name + " is empty")
	case len(s) > MaxKeyBytes:
		return invalid(name + " is too long")
	}
	return checkText(name, s, MaxKeyBytes)
}

func checkText(name, s string, limit int) error {
	switch {
	case len(s) > limit:
		return invalid(name + " is too long")
	case !utf8.ValidString(s):
		return invalid(name + " is not valid UTF-8")
	case strings.IndexByte(s, 0) >= 0:
		return invalid(name + " contains a NUL byte")
	}
	return nil
}

// clone returns a deep copy with normalized labels.
func (d Document) clone() Document {
	d.Access = labels(d.Access)
	d.Fields = maps.Clone(d.Fields)
	d.Metadata = maps.Clone(d.Metadata)
	return d
}

// labels returns sorted, distinct labels, never nil.
func labels(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	out = slices.Compact(out)
	if out == nil {
		out = []string{}
	}
	return out
}

// visible reports whether a caller holding principals may see a document.
func visible(owner string, access, principals []string) bool {
	if slices.Contains(access, Public) {
		return true
	}
	for _, p := range principals {
		if p != "" && (p == owner || slices.Contains(access, p)) {
			return true
		}
	}
	return false
}

func (d Document) expired(now time.Time) bool {
	return !d.ExpiresAt.IsZero() && !d.ExpiresAt.After(now)
}

// contentHash identifies what is indexed for a document, so that a write
// that changes only access, metadata or expiry does not chunk and embed the
// text again.
func contentHash(d Document, c Chunker, embedder string) string {
	h := sha256.New()
	write := func(s string) {
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	maxRunes, overlap := c.limits()
	var n [16]byte
	binary.LittleEndian.PutUint64(n[:8], uint64(maxRunes))
	binary.LittleEndian.PutUint64(n[8:], uint64(overlap))
	h.Write(n[:])
	write(embedder)
	write(d.Title)
	write(d.Text)
	for _, k := range slices.Sorted(maps.Keys(d.Fields)) {
		write(k)
		write(d.Fields[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Scope selects documents to delete. At least one field must be set; all
// set fields must match.
type Scope struct {
	// Namespace is a namespace or a pattern ending in "/*", which matches
	// every namespace under that prefix: "acme/*" matches "acme/chat" and
	// "acme/docs/2026", not "acme".
	Namespace string
	// Owner matches documents with this owner.
	Owner string
}

// Validate reports whether the scope selects anything. Errors wrap
// [ErrInvalid].
func (s Scope) Validate() error {
	if s.Namespace == "" && s.Owner == "" {
		return invalid("scope is empty")
	}
	if s.Namespace != "" {
		if _, _, err := splitPattern(s.Namespace); err != nil {
			return err
		}
	}
	return checkKey("owner", s.Owner, false)
}

// splitPattern classifies a namespace pattern as exact or as a prefix.
func splitPattern(p string) (exact, prefix string, err error) {
	if err := checkKey("namespace", p, true); err != nil {
		return "", "", err
	}
	if base, ok := strings.CutSuffix(p, "/*"); ok {
		if base == "" || strings.Contains(base, "*") {
			return "", "", invalid("bad namespace pattern " + p)
		}
		return "", base + "/", nil
	}
	if strings.Contains(p, "*") {
		return "", "", invalid("bad namespace pattern " + p)
	}
	return p, "", nil
}

// namespaces holds the exact namespaces and prefixes of a query.
type namespaces struct {
	exact, prefixes []string
}

func parseNamespaces(patterns []string) (namespaces, error) {
	var ns namespaces
	if len(patterns) == 0 {
		return ns, invalid("query names no namespace")
	}
	for _, p := range patterns {
		exact, prefix, err := splitPattern(p)
		if err != nil {
			return ns, err
		}
		if exact != "" {
			ns.exact = append(ns.exact, exact)
		} else {
			ns.prefixes = append(ns.prefixes, prefix)
		}
	}
	return ns, nil
}

func (ns namespaces) match(namespace string) bool {
	if slices.Contains(ns.exact, namespace) {
		return true
	}
	for _, p := range ns.prefixes {
		if strings.HasPrefix(namespace, p) {
			return true
		}
	}
	return false
}
