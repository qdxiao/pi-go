package cloudstore

import (
	"context"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	pi "github.com/qdxiao/pi-go"
)

type S3API interface {
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	DeleteObject(context.Context, *s3.DeleteObjectInput, ...func(*s3.Options)) (*s3.DeleteObjectOutput, error)
}
type S3Backend struct {
	Clients func(context.Context, pi.Scope) (S3API, error)
}

func (b S3Backend) client(ctx context.Context, scope pi.Scope) (S3API, error) {
	if b.Clients == nil {
		return nil, pi.ErrInvalidInput
	}
	c, e := b.Clients(ctx, scope)
	if e == nil && c == nil {
		e = pi.ErrInvalidInput
	}
	return c, e
}
func (b S3Backend) Put(ctx context.Context, scope pi.Scope, loc Location, key string, body io.Reader, size int64, metadata map[string]string, contentType string) (ObjectInfo, error) {
	c, e := b.client(ctx, scope)
	if e != nil {
		return ObjectInfo{}, e
	}
	input := &s3.PutObjectInput{Bucket: aws.String(loc.Bucket), Key: aws.String(key), Body: body, Metadata: metadata, ContentType: aws.String(contentType), IfNoneMatch: aws.String("*")}
	if size >= 0 {
		input.ContentLength = &size
	}
	result, e := c.PutObject(ctx, input, func(o *s3.Options) {
		o.Retryer = aws.NopRetryer{}
		o.APIOptions = append(o.APIOptions, v4.SwapComputePayloadSHA256ForUnsignedPayloadMiddleware)
	})
	if e != nil {
		return ObjectInfo{}, e
	}
	return ObjectInfo{Version: aws.ToString(result.VersionId)}, nil
}
func (b S3Backend) Get(ctx context.Context, scope pi.Scope, loc Location, key, version string) (ObjectInfo, io.ReadCloser, error) {
	c, e := b.client(ctx, scope)
	if e != nil {
		return ObjectInfo{}, nil, e
	}
	input := &s3.GetObjectInput{Bucket: aws.String(loc.Bucket), Key: aws.String(key)}
	if version != "" {
		input.VersionId = &version
	}
	result, e := c.GetObject(ctx, input)
	if e != nil {
		return ObjectInfo{}, nil, e
	}
	return ObjectInfo{Version: aws.ToString(result.VersionId), ContentType: aws.ToString(result.ContentType), Size: aws.ToInt64(result.ContentLength), Metadata: result.Metadata}, result.Body, nil
}
func (b S3Backend) Delete(ctx context.Context, scope pi.Scope, loc Location, key, version string) error {
	c, e := b.client(ctx, scope)
	if e != nil {
		return e
	}
	input := &s3.DeleteObjectInput{Bucket: aws.String(loc.Bucket), Key: aws.String(key)}
	if version != "" {
		input.VersionId = &version
	}
	_, e = c.DeleteObject(ctx, input)
	return e
}
