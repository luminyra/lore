package lore

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/luminyra/errs"
)

// Embedder turns texts into vectors, usually by calling an embedding model,
// for example an OpenAI-compatible /v1/embeddings endpoint. It returns one
// vector per text, in order, all of the same length. lore normalizes the
// vectors to unit length and compares them by cosine similarity.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}

// EmbedFunc adapts a function to [Embedder].
type EmbedFunc func(ctx context.Context, texts []string) ([][]float32, error)

// Embed calls f.
func (f EmbedFunc) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	return f(ctx, texts)
}

// embed calls e in batches and checks and normalizes what it returns.
func embed(ctx context.Context, e Embedder, texts []string, batch, dims int) ([][]float32, error) {
	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += batch {
		part := texts[start:min(start+batch, len(texts))]
		vecs, err := e.Embed(ctx, part)
		if err != nil {
			return nil, errs.Wrap(fmt.Errorf("%w: %w", ErrEmbedding, err), "lore: embed")
		}
		if len(vecs) != len(part) {
			return nil, errs.Wrap(ErrEmbedding, fmt.Sprintf("lore: embedder returned %d vectors for %d texts", len(vecs), len(part)))
		}
		for _, v := range vecs {
			if dims == 0 {
				dims = len(v)
			}
			if len(v) == 0 || len(v) != dims {
				return nil, errs.Wrap(ErrEmbedding, fmt.Sprintf("lore: embedder returned a vector of %d dimensions, want %d", len(v), dims))
			}
			u, ok := unit(v)
			if !ok {
				return nil, errs.Wrap(ErrEmbedding, "lore: embedder returned a zero or non-finite vector")
			}
			out = append(out, u)
		}
	}
	return out, nil
}

// unit returns v scaled to length 1, or false if that is impossible.
func unit(v []float32) ([]float32, bool) {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil, false
	}
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / norm)
	}
	return out, true
}

// dot returns the dot product of two vectors of the same length.
func dot(a, b []float32) float64 {
	var s float64
	for i := range a {
		s += float64(a[i]) * float64(b[i])
	}
	return s
}

// encodeVector packs v as little-endian float32s.
func encodeVector(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(x))
	}
	return b
}

func decodeVector(b []byte) []float32 {
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

// vectorLiteral formats v as pgvector's text input, "[1,2,3]".
func vectorLiteral(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'g', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}
