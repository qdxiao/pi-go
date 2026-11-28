package memory

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"sync"
	"time"

	pi "github.com/qdxiao/pi-go"
)

type artifactRecord struct {
	ref  pi.Artifact
	body []byte
}
type Artifacts struct {
	mu      sync.RWMutex
	records map[string]artifactRecord
	max     int64
}

func NewArtifacts(maxBytes int64) (*Artifacts, error) {
	if maxBytes == 0 {
		maxBytes = 32 << 20
	}
	if maxBytes < 1 {
		return nil, pi.ErrInvalidInput
	}
	return &Artifacts{records: map[string]artifactRecord{}, max: maxBytes}, nil
}
func (s *Artifacts) PutStream(ctx context.Context, scope pi.Scope, reader io.Reader, o pi.ArtifactOptions) (pi.Artifact, error) {
	if reader == nil {
		return pi.Artifact{}, pi.ErrInvalidInput
	}
	if e := pi.ValidateArtifactOptions(o, s.max); e != nil {
		return pi.Artifact{}, e
	}
	limit := pi.ArtifactLimit(o, s.max)
	bounded, e := pi.NewVerifiedArtifactReader(ctx, io.NopCloser(reader), pi.Artifact{}, limit)
	if e != nil {
		return pi.Artifact{}, e
	}
	defer bounded.Close()
	data, e := io.ReadAll(bounded)
	if e != nil {
		return pi.Artifact{}, e
	}
	if o.Size >= 0 && int64(len(data)) != o.Size {
		return pi.Artifact{}, pi.ErrInvalidInput
	}
	var id [16]byte
	if _, e = rand.Read(id[:]); e != nil {
		return pi.Artifact{}, e
	}
	hash := pi.ContentHash(data)
	a := pi.Artifact{URI: "memory://artifacts/" + hex.EncodeToString(id[:]), Version: hash, Hash: hash, Size: int64(len(data)), ContentType: o.ContentType}
	if !o.ExpiresAt.IsZero() {
		a.ExpiresAt = o.ExpiresAt.Unix()
	}
	if e = ctx.Err(); e != nil {
		return pi.Artifact{}, e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[pi.StorageKey(scope, a.URI)] = artifactRecord{ref: a, body: bytes.Clone(data)}
	return a, nil
}
func (s *Artifacts) Open(ctx context.Context, scope pi.Scope, a pi.Artifact) (pi.ArtifactReader, error) {
	if e := ctx.Err(); e != nil {
		return pi.ArtifactReader{}, e
	}
	s.mu.RLock()
	record, ok := s.records[pi.StorageKey(scope, a.URI)]
	s.mu.RUnlock()
	if !ok || a.Version != record.ref.Version || pi.ArtifactExpired(record.ref, time.Now()) {
		return pi.ArtifactReader{}, pi.ErrNotFound
	}
	if a.Hash != "" && a.Hash != record.ref.Hash || a.ContentType != "" && a.ContentType != record.ref.ContentType || a.Size > 0 && a.Size != record.ref.Size {
		return pi.ArtifactReader{}, pi.ErrInvalidInput
	}
	body, e := pi.NewVerifiedArtifactReader(ctx, io.NopCloser(bytes.NewReader(record.body)), record.ref, s.max)
	return pi.ArtifactReader{Artifact: record.ref, Body: body}, e
}
func (s *Artifacts) Put(ctx context.Context, scope pi.Scope, data []byte, contentType string) (pi.Artifact, error) {
	return s.PutStream(ctx, scope, bytes.NewReader(data), pi.ArtifactOptions{ContentType: contentType, Size: int64(len(data))})
}
func (s *Artifacts) Get(ctx context.Context, scope pi.Scope, a pi.Artifact) ([]byte, error) {
	r, e := s.Open(ctx, scope, a)
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	return io.ReadAll(r.Body)
}
func (s *Artifacts) Delete(ctx context.Context, scope pi.Scope, a pi.Artifact) error {
	if e := ctx.Err(); e != nil {
		return e
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := pi.StorageKey(scope, a.URI)
	record, ok := s.records[key]
	if !ok || record.ref.Version != a.Version {
		return pi.ErrNotFound
	}
	delete(s.records, key)
	return nil
}

var _ pi.ArtifactStore = (*Artifacts)(nil)
var _ pi.StreamingArtifactStore = (*Artifacts)(nil)
