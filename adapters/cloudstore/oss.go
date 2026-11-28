package cloudstore

import (
	"context"
	"io"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/retry"
	pi "github.com/qdxiao/pi-go"
)

type OSSAPI interface {
	PutObject(context.Context, *oss.PutObjectRequest, ...func(*oss.Options)) (*oss.PutObjectResult, error)
	GetObject(context.Context, *oss.GetObjectRequest, ...func(*oss.Options)) (*oss.GetObjectResult, error)
	DeleteObject(context.Context, *oss.DeleteObjectRequest, ...func(*oss.Options)) (*oss.DeleteObjectResult, error)
}
type OSSBackend struct {
	Clients func(context.Context, pi.Scope) (OSSAPI, error)
}

func (b OSSBackend) client(ctx context.Context, scope pi.Scope) (OSSAPI, error) {
	if b.Clients == nil {
		return nil, pi.ErrInvalidInput
	}
	c, e := b.Clients(ctx, scope)
	if e == nil && c == nil {
		e = pi.ErrInvalidInput
	}
	return c, e
}
func (b OSSBackend) Put(ctx context.Context, scope pi.Scope, loc Location, key string, body io.Reader, size int64, metadata map[string]string, contentType string) (ObjectInfo, error) {
	c, e := b.client(ctx, scope)
	if e != nil {
		return ObjectInfo{}, e
	}
	forbid := "true"
	input := &oss.PutObjectRequest{Bucket: &loc.Bucket, Key: &key, Body: body, Metadata: metadata, ContentType: &contentType, ForbidOverwrite: &forbid}
	if size >= 0 {
		input.ContentLength = &size
	}
	result, e := c.PutObject(ctx, input, func(o *oss.Options) { o.Retryer = retry.NopRetryer{} })
	if e != nil {
		return ObjectInfo{}, e
	}
	return ObjectInfo{Version: oss.ToString(result.VersionId)}, nil
}
func (b OSSBackend) Get(ctx context.Context, scope pi.Scope, loc Location, key, version string) (ObjectInfo, io.ReadCloser, error) {
	c, e := b.client(ctx, scope)
	if e != nil {
		return ObjectInfo{}, nil, e
	}
	input := &oss.GetObjectRequest{Bucket: &loc.Bucket, Key: &key}
	if version != "" {
		input.VersionId = &version
	}
	result, e := c.GetObject(ctx, input)
	if e != nil {
		return ObjectInfo{}, nil, e
	}
	return ObjectInfo{Version: oss.ToString(result.VersionId), ContentType: oss.ToString(result.ContentType), Size: result.ContentLength, Metadata: result.Metadata}, result.Body, nil
}
func (b OSSBackend) Delete(ctx context.Context, scope pi.Scope, loc Location, key, version string) error {
	c, e := b.client(ctx, scope)
	if e != nil {
		return e
	}
	input := &oss.DeleteObjectRequest{Bucket: &loc.Bucket, Key: &key}
	if version != "" {
		input.VersionId = &version
	}
	_, e = c.DeleteObject(ctx, input)
	return e
}
