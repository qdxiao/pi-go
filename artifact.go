package pi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"time"
)

type ArtifactOptions struct {
	ContentType string
	// Size -1 means unknown; nonnegative sizes must match actual content.
	Size, MaxBytes int64
	ExpiresAt      time.Time
}
type ArtifactReader struct {
	Artifact Artifact
	Body     io.ReadCloser
}

// StreamingArtifactStore never embeds object bodies in Run snapshots. Callers
// must read to EOF to verify the content hash and always close the reader.
type StreamingArtifactStore interface {
	PutStream(context.Context, Scope, io.Reader, ArtifactOptions) (Artifact, error)
	Open(context.Context, Scope, Artifact) (ArtifactReader, error)
	Delete(context.Context, Scope, Artifact) error
}

func ValidateArtifactOptions(o ArtifactOptions, max int64) error {
	if o.ContentType == "" || o.Size < -1 || max < 1 || o.MaxBytes < 0 || o.Size > max || o.MaxBytes > max || o.MaxBytes > 0 && o.Size > o.MaxBytes || !o.ExpiresAt.IsZero() && !o.ExpiresAt.After(time.Now()) {
		return fmt.Errorf("%w: invalid artifact options", ErrInvalidInput)
	}
	return nil
}
func ArtifactLimit(o ArtifactOptions, max int64) int64 {
	if o.MaxBytes > 0 && o.MaxBytes < max {
		return o.MaxBytes
	}
	return max
}
func ArtifactExpired(a Artifact, now time.Time) bool {
	return a.ExpiresAt > 0 && now.Unix() >= a.ExpiresAt
}

// NewVerifiedArtifactReader applies context, byte/length bounds and SHA256 on
// streamed reads. Early Close does not claim that unread bytes were verified.
func NewVerifiedArtifactReader(ctx context.Context, body io.ReadCloser, a Artifact, max int64) (io.ReadCloser, error) {
	if body == nil || max < 1 || a.Size < 0 || a.Size > max || a.Hash != "" && !validHash(a.Hash) {
		return nil, ErrInvalidInput
	}
	if ArtifactExpired(a, time.Now()) {
		return nil, ErrNotFound
	}
	return &verifiedReader{ctx: ctx, body: body, expected: a, max: max, sum: sha256.New()}, nil
}

type verifiedReader struct {
	ctx      context.Context
	body     io.ReadCloser
	expected Artifact
	max, n   int64
	sum      hash.Hash
	ended    bool
}

func (r *verifiedReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	if r.ended {
		return 0, io.EOF
	}
	remaining := r.max - r.n
	if remaining < 0 {
		return 0, ErrBudget
	}
	if int64(len(p)) > remaining {
		p = p[:min(int64(len(p)), remaining+1)]
	}
	n, e := r.body.Read(p)
	r.n += int64(n)
	_, _ = r.sum.Write(p[:n])
	if r.n > r.max {
		return n, fmt.Errorf("%w: artifact byte limit", ErrBudget)
	}
	if e == io.EOF {
		r.ended = true
		if r.expected.Size > 0 && r.n != r.expected.Size {
			return n, fmt.Errorf("%w: artifact size mismatch", ErrInvalidState)
		}
		if r.expected.Hash != "" && r.expected.Hash != "sha256:"+hex.EncodeToString(r.sum.Sum(nil)) {
			return n, fmt.Errorf("%w: artifact hash mismatch", ErrInvalidState)
		}
	}
	return n, e
}
func (r *verifiedReader) Close() error { return r.body.Close() }
