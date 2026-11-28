// Package cloudstore provides optional S3 and OSS resource/artifact adapters.
// Clients, credentials and bucket/prefix routing are supplied by the host.
package cloudstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	pi "github.com/qdxiao/pi-go"
)

type Location struct{ Bucket, Prefix string }
type Locator func(context.Context, pi.Scope) (Location, error)
type ObjectInfo struct {
	Version, ContentType string
	Size                 int64
	Metadata             map[string]string
}
type Backend interface {
	Put(context.Context, pi.Scope, Location, string, io.Reader, int64, map[string]string, string) (ObjectInfo, error)
	Get(context.Context, pi.Scope, Location, string, string) (ObjectInfo, io.ReadCloser, error)
	Delete(context.Context, pi.Scope, Location, string, string) error
}
type Options struct {
	Backend                    Backend
	Locate                     Locator
	Scheme                     string
	MaxBytes, MaxResourceBytes int64
}
type Store struct{ options Options }

func New(options Options) (*Store, error) {
	if options.Backend == nil || options.Locate == nil || options.Scheme != "s3" && options.Scheme != "oss" {
		return nil, pi.ErrInvalidInput
	}
	if options.MaxBytes == 0 {
		options.MaxBytes = 256 << 20
	}
	if options.MaxResourceBytes == 0 {
		options.MaxResourceBytes = 256 << 10
	}
	if options.MaxBytes < 1 || options.MaxBytes > 5<<30 || options.MaxResourceBytes < 1 || options.MaxResourceBytes > options.MaxBytes {
		return nil, pi.ErrInvalidInput
	}
	return &Store{options: options}, nil
}
func (s *Store) location(ctx context.Context, scope pi.Scope) (Location, string, error) {
	location, e := s.options.Locate(ctx, scope)
	if e != nil {
		return Location{}, "", e
	}
	location.Prefix = strings.Trim(location.Prefix, "/")
	if location.Bucket == "" || strings.ContainsAny(location.Bucket, "/:@?#\\\x00") || strings.ContainsAny(location.Prefix, "\\\x00") || location.Prefix == ".." || strings.HasPrefix(location.Prefix, "../") || location.Prefix != "" && path.Clean(location.Prefix) != location.Prefix {
		return Location{}, "", pi.ErrInvalidInput
	}
	prefix := pi.ScopeKey(scope) + "/"
	if location.Prefix != "" {
		prefix = location.Prefix + "/" + prefix
	}
	return location, prefix, nil
}
func (s *Store) parse(ctx context.Context, scope pi.Scope, uri string) (Location, string, error) {
	location, prefix, e := s.location(ctx, scope)
	if e != nil {
		return Location{}, "", e
	}
	u, e := url.Parse(uri)
	if e != nil || u == nil || u.Scheme != s.options.Scheme || u.Host != location.Bucket || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Location{}, "", pi.ErrPermission
	}
	key := strings.TrimPrefix(u.Path, "/")
	if !strings.HasPrefix(key, prefix) || key == prefix || path.Clean(key) != key || strings.ContainsAny(key, "\\\x00") {
		return Location{}, "", pi.ErrPermission
	}
	return location, key, nil
}

type uploadReader struct {
	ctx    context.Context
	reader io.Reader
	max, n int64
	sum    hash.Hash
	ended  bool
}

func (r *uploadReader) Read(p []byte) (int, error) {
	if e := r.ctx.Err(); e != nil {
		return 0, e
	}
	left := r.max - r.n
	if left < 0 {
		return 0, pi.ErrBudget
	}
	if int64(len(p)) > left {
		p = p[:min(int64(len(p)), left+1)]
	}
	n, e := r.reader.Read(p)
	r.n += int64(n)
	_, _ = r.sum.Write(p[:n])
	if r.n > r.max {
		return n, pi.ErrBudget
	}
	if e == io.EOF {
		r.ended = true
	}
	return n, e
}
func (s *Store) PutStream(ctx context.Context, scope pi.Scope, reader io.Reader, o pi.ArtifactOptions) (pi.Artifact, error) {
	if reader == nil {
		return pi.Artifact{}, pi.ErrInvalidInput
	}
	if e := pi.ValidateArtifactOptions(o, s.options.MaxBytes); e != nil {
		return pi.Artifact{}, e
	}
	location, prefix, e := s.location(ctx, scope)
	if e != nil {
		return pi.Artifact{}, e
	}
	var id [16]byte
	if _, e = rand.Read(id[:]); e != nil {
		return pi.Artifact{}, e
	}
	key := prefix + hex.EncodeToString(id[:])
	metadata := map[string]string{}
	if !o.ExpiresAt.IsZero() {
		metadata["pi-go-expires-at"] = strconv.FormatInt(o.ExpiresAt.Unix(), 10)
	}
	body := &uploadReader{ctx: ctx, reader: reader, max: pi.ArtifactLimit(o, s.options.MaxBytes), sum: sha256.New()}
	info, e := s.options.Backend.Put(ctx, scope, location, key, body, o.Size, metadata, o.ContentType)
	if e != nil {
		return pi.Artifact{}, e
	}
	// SDKs may stop after Content-Length; explicitly detect trailing input before
	// returning a reference. Failed/ambiguous uploads may leave orphan objects;
	// host bucket lifecycle rules must clean unreferenced random upload keys.
	if !body.ended {
		var probe [1]byte
		n, readErr := body.Read(probe[:])
		if n != 0 || readErr != io.EOF {
			return pi.Artifact{}, fmt.Errorf("%w: upload length mismatch", pi.ErrInvalidInput)
		}
	}
	if o.Size >= 0 && body.n != o.Size {
		return pi.Artifact{}, pi.ErrInvalidInput
	}
	if e = ctx.Err(); e != nil {
		return pi.Artifact{}, e
	}
	hash := "sha256:" + hex.EncodeToString(body.sum.Sum(nil))
	version := info.Version
	if version == "" || version == "null" {
		version = hash
	}
	u := url.URL{Scheme: s.options.Scheme, Host: location.Bucket, Path: "/" + key}
	a := pi.Artifact{URI: u.String(), Version: version, Hash: hash, ContentType: o.ContentType, Size: body.n}
	if !o.ExpiresAt.IsZero() {
		a.ExpiresAt = o.ExpiresAt.Unix()
	}
	return a, nil
}
func (s *Store) Open(ctx context.Context, scope pi.Scope, a pi.Artifact) (pi.ArtifactReader, error) {
	location, key, e := s.parse(ctx, scope, a.URI)
	if e != nil {
		return pi.ArtifactReader{}, e
	}
	if a.Version == "" || a.Version == "null" || pi.ArtifactExpired(a, time.Now()) {
		return pi.ArtifactReader{}, pi.ErrNotFound
	}
	version := a.Version
	expectedHash := a.Hash
	if strings.HasPrefix(version, "sha256:") {
		if expectedHash != "" && expectedHash != version {
			return pi.ArtifactReader{}, pi.ErrInvalidInput
		}
		expectedHash = version
		version = ""
	}
	info, body, e := s.options.Backend.Get(ctx, scope, location, key, version)
	if e != nil {
		return pi.ArtifactReader{}, e
	}
	if body == nil {
		return pi.ArtifactReader{}, pi.ErrInvalidState
	}
	fail := func(e error) (pi.ArtifactReader, error) { body.Close(); return pi.ArtifactReader{}, e }
	if version != "" && info.Version != version {
		return fail(pi.ErrInvalidState)
	}
	if info.Size < 0 {
		info.Size = 0
	}
	if a.Size > 0 && info.Size > 0 && a.Size != info.Size || a.ContentType != "" && info.ContentType != "" && a.ContentType != info.ContentType {
		return fail(pi.ErrInvalidState)
	}
	actual := a
	actual.Hash = expectedHash
	actual.Size = info.Size
	if actual.ContentType == "" {
		actual.ContentType = info.ContentType
	}
	if expires := info.Metadata["pi-go-expires-at"]; expires != "" {
		n, e := strconv.ParseInt(expires, 10, 64)
		if e != nil {
			return fail(pi.ErrInvalidState)
		}
		actual.ExpiresAt = n
	}
	verified, e := pi.NewVerifiedArtifactReader(ctx, body, actual, s.options.MaxBytes)
	if e != nil {
		return fail(e)
	}
	return pi.ArtifactReader{Artifact: actual, Body: verified}, nil
}
func (s *Store) Delete(ctx context.Context, scope pi.Scope, a pi.Artifact) error {
	location, key, e := s.parse(ctx, scope, a.URI)
	if e != nil {
		return e
	}
	if a.Version == "" || a.Version == "null" {
		return pi.ErrInvalidInput
	}
	version := a.Version
	if strings.HasPrefix(version, "sha256:") {
		version = ""
	}
	return s.options.Backend.Delete(ctx, scope, location, key, version)
}
func (s *Store) Put(ctx context.Context, scope pi.Scope, data []byte, contentType string) (pi.Artifact, error) {
	return s.PutStream(ctx, scope, bytes.NewReader(data), pi.ArtifactOptions{ContentType: contentType, Size: int64(len(data))})
}
func (s *Store) Get(ctx context.Context, scope pi.Scope, a pi.Artifact) ([]byte, error) {
	r, e := s.Open(ctx, scope, a)
	if e != nil {
		return nil, e
	}
	defer r.Body.Close()
	return io.ReadAll(r.Body)
}
func (s *Store) Resolve(ctx context.Context, scope pi.Scope, ref pi.ResourceRef) (pi.Resource, error) {
	r, e := s.Open(ctx, scope, pi.Artifact{URI: ref.URI, Version: ref.Version})
	if e != nil {
		return pi.Resource{}, e
	}
	defer r.Body.Close()
	data, e := io.ReadAll(io.LimitReader(r.Body, s.options.MaxResourceBytes+1))
	if e != nil {
		return pi.Resource{}, e
	}
	if int64(len(data)) > s.options.MaxResourceBytes {
		return pi.Resource{}, pi.ErrBudget
	}
	return pi.Resource{Ref: ref, Content: string(data), Hash: pi.ContentHash(data)}, nil
}

var _ pi.ResourceResolver = (*Store)(nil)
var _ pi.ArtifactStore = (*Store)(nil)
var _ pi.StreamingArtifactStore = (*Store)(nil)
