package cloudstore_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss"
	"github.com/aliyun/alibabacloud-oss-go-sdk-v2/oss/credentials"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	pi "github.com/qdxiao/pi-go"
	cloud "github.com/qdxiao/pi-go/adapters/cloudstore"
)

type object struct {
	body                []byte
	contentType, expiry string
}
type wire struct {
	t         *testing.T
	scheme    string
	mu        sync.Mutex
	objects   map[string]object
	corrupt   bool
	versioned bool
	requests  int
}

func (wire *wire) serve(w http.ResponseWriter, r *http.Request) {
	wire.mu.Lock()
	defer wire.mu.Unlock()
	wire.requests++
	if !strings.Contains(r.Header.Get("Authorization"), "Credential=test/") {
		wire.t.Errorf("missing SDK signing for %s", wire.scheme)
	}
	prefix := "x-amz-"
	if wire.scheme == "oss" {
		prefix = "x-oss-"
	}
	key := r.URL.Path
	w.Header().Set("x-amz-request-id", "test")
	w.Header().Set("x-oss-request-id", "test")
	if wire.versioned {
		w.Header().Set(prefix+"version-id", "version-1")
	}
	switch r.Method {
	case http.MethodPut:
		data, e := io.ReadAll(r.Body)
		if e != nil {
			w.WriteHeader(400)
			return
		}
		wire.objects[key] = object{body: data, contentType: r.Header.Get("Content-Type"), expiry: r.Header.Get(prefix + "meta-pi-go-expires-at")}
		w.Header().Set("ETag", `"etag"`)
		w.WriteHeader(200)
	case http.MethodGet:
		item, ok := wire.objects[key]
		if !ok {
			w.WriteHeader(404)
			return
		}
		if wire.versioned && r.URL.Query().Get("versionId") != "version-1" {
			wire.t.Error("pinned version not requested")
		}
		w.Header().Set("Content-Type", item.contentType)
		if item.expiry != "" {
			w.Header().Set(prefix+"meta-pi-go-expires-at", item.expiry)
		}
		body := item.body
		if wire.corrupt {
			body = []byte("corrupt")
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		_, _ = w.Write(body)
	case http.MethodDelete:
		delete(wire.objects, key)
		w.WriteHeader(204)
	default:
		w.WriteHeader(405)
	}
}
func setup(t *testing.T, scheme string, versioned bool) (*cloud.Store, *wire) {
	w := &wire{t: t, scheme: scheme, objects: map[string]object{}, versioned: versioned}
	server := httptest.NewTLSServer(http.HandlerFunc(w.serve))
	t.Cleanup(server.Close)
	var backend cloud.Backend
	if scheme == "s3" {
		client := s3.NewFromConfig(aws.Config{Region: "us-east-1", HTTPClient: server.Client(), Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "secret"}, nil
		}), RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired}, func(o *s3.Options) { o.BaseEndpoint = &server.URL; o.UsePathStyle = true })
		backend = cloud.S3Backend{Clients: func(context.Context, pi.Scope) (cloud.S3API, error) { return client, nil }}
	} else {
		client := oss.NewClient(oss.LoadDefaultConfig().WithRegion("cn-hangzhou").WithEndpoint(server.URL).WithUsePathStyle(true).WithHttpClient(server.Client()).WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "secret")))
		backend = cloud.OSSBackend{Clients: func(context.Context, pi.Scope) (cloud.OSSAPI, error) { return client, nil }}
	}
	store, e := cloud.New(cloud.Options{Backend: backend, Locate: func(context.Context, pi.Scope) (cloud.Location, error) {
		return cloud.Location{Bucket: "test-bucket", Prefix: "pi-go"}, nil
	}, Scheme: scheme, MaxBytes: 1 << 20, MaxResourceBytes: 128 << 10})
	if e != nil {
		t.Fatal(e)
	}
	return store, w
}
func TestRealSDKWireRoundTrip(t *testing.T) {
	for _, scheme := range []string{"s3", "oss"} {
		for _, versioned := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/versioned=%v", scheme, versioned), func(t *testing.T) {
				store, wire := setup(t, scheme, versioned)
				ctx := context.Background()
				scope := pi.Scope{TenantID: "tenant", UserID: "user", ProjectID: "project"}
				data := strings.Repeat("content", 10000)
				unknown, e := store.PutStream(ctx, scope, strings.NewReader("unknown-length"), pi.ArtifactOptions{ContentType: "text/plain", Size: -1})
				if e != nil {
					t.Fatalf("unknown length upload: %v", e)
				}
				unknownData, e := store.Get(ctx, scope, unknown)
				if e != nil || string(unknownData) != "unknown-length" {
					t.Fatalf("unknown length round trip %q %v", unknownData, e)
				}
				if e = store.Delete(ctx, scope, unknown); e != nil {
					t.Fatal(e)
				}
				a, e := store.PutStream(ctx, scope, strings.NewReader(data), pi.ArtifactOptions{ContentType: "text/plain", Size: int64(len(data)), ExpiresAt: time.Now().Add(time.Hour)})
				if e != nil {
					t.Fatal(e)
				}
				if versioned && a.Version != "version-1" || !versioned && a.Version != pi.ContentHash([]byte(data)) {
					t.Fatalf("bad version %q", a.Version)
				}
				read, e := store.Open(ctx, scope, a)
				if e != nil {
					t.Fatal(e)
				}
				got, e := io.ReadAll(read.Body)
				read.Body.Close()
				if e != nil || string(got) != data {
					t.Fatalf("len=%d expected=%d err=%v", len(got), len(data), e)
				}
				r, e := store.Resolve(ctx, scope, pi.ResourceRef{URI: a.URI, Version: a.Version})
				if e != nil || r.Hash != a.Hash || r.Content != data {
					t.Fatal(e)
				}
				wire.mu.Lock()
				before := wire.requests
				wire.mu.Unlock()
				if _, e = store.Open(ctx, pi.Scope{TenantID: "other"}, a); !errors.Is(e, pi.ErrPermission) {
					t.Fatalf("cross tenant: %v", e)
				}
				wire.mu.Lock()
				after := wire.requests
				wire.mu.Unlock()
				if after != before {
					t.Fatal("cross tenant reached cloud SDK")
				}
				if e = store.Delete(ctx, scope, a); e != nil {
					t.Fatal(e)
				}
				if _, e = store.Open(ctx, scope, a); e == nil {
					t.Fatal("deleted object available")
				}
			})
		}
	}
}
func TestCorruptionBoundsAndTraversal(t *testing.T) {
	for _, scheme := range []string{"s3", "oss"} {
		t.Run(scheme, func(t *testing.T) {
			store, wire := setup(t, scheme, false)
			ctx := context.Background()
			scope := pi.Scope{TenantID: "a"}
			a, e := store.Put(ctx, scope, []byte("original"), "text/plain")
			if e != nil {
				t.Fatal(e)
			}
			wire.mu.Lock()
			wire.corrupt = true
			wire.mu.Unlock()
			if _, e = store.Get(ctx, scope, a); !errors.Is(e, pi.ErrInvalidState) {
				t.Fatalf("corruption: %v", e)
			}
			bad := a
			bad.URI = scheme + "://test-bucket/pi-go/" + pi.ScopeKey(scope) + "/../other/file"
			if _, e = store.Open(ctx, scope, bad); !errors.Is(e, pi.ErrPermission) {
				t.Fatal("path traversal")
			}
			if _, e = store.PutStream(ctx, scope, strings.NewReader(strings.Repeat("x", 1025)), pi.ArtifactOptions{ContentType: "text/plain", Size: -1, MaxBytes: 1024}); e == nil {
				t.Fatal("oversize upload accepted")
			}
		})
	}
}
func TestLiveS3AndOSS(t *testing.T) {
	if os.Getenv("CLOUD_LIVE") != "1" {
		t.Skip("set CLOUD_LIVE=1 with dedicated S3/OSS bucket credentials")
	}
	configured := false
	for _, scheme := range []string{"s3", "oss"} {
		prefix := "PI_GO_" + strings.ToUpper(scheme) + "_"
		bucket := os.Getenv(prefix + "BUCKET")
		if bucket == "" {
			continue
		}
		configured = true
		t.Run(scheme, func(t *testing.T) {
			region := os.Getenv(prefix + "REGION")
			if region == "" {
				t.Fatal("explicit cloud test region required")
			}
			var backend cloud.Backend
			if scheme == "s3" {
				id, secret, token := os.Getenv("AWS_ACCESS_KEY_ID"), os.Getenv("AWS_SECRET_ACCESS_KEY"), os.Getenv("AWS_SESSION_TOKEN")
				if id == "" || secret == "" {
					t.Fatal("AWS test credentials missing")
				}
				client := s3.NewFromConfig(aws.Config{Region: region, Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
					return aws.Credentials{AccessKeyID: id, SecretAccessKey: secret, SessionToken: token}, nil
				}), RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired}, func(o *s3.Options) {
					if endpoint := os.Getenv(prefix + "ENDPOINT"); endpoint != "" {
						o.BaseEndpoint = &endpoint
						o.UsePathStyle = true
					}
				})
				backend = cloud.S3Backend{Clients: func(context.Context, pi.Scope) (cloud.S3API, error) { return client, nil }}
			} else {
				id, secret, token := os.Getenv("OSS_ACCESS_KEY_ID"), os.Getenv("OSS_ACCESS_KEY_SECRET"), os.Getenv("OSS_SESSION_TOKEN")
				if id == "" || secret == "" {
					t.Fatal("OSS test credentials missing")
				}
				config := oss.LoadDefaultConfig().WithRegion(region).WithCredentialsProvider(credentials.NewStaticCredentialsProvider(id, secret, token))
				if endpoint := os.Getenv(prefix + "ENDPOINT"); endpoint != "" {
					config = config.WithEndpoint(endpoint)
				}
				client := oss.NewClient(config)
				backend = cloud.OSSBackend{Clients: func(context.Context, pi.Scope) (cloud.OSSAPI, error) { return client, nil }}
			}
			store, e := cloud.New(cloud.Options{Backend: backend, Scheme: scheme, Locate: func(context.Context, pi.Scope) (cloud.Location, error) {
				return cloud.Location{Bucket: bucket, Prefix: "pi-go-validation"}, nil
			}})
			if e != nil {
				t.Fatal(e)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			scope := pi.Scope{TenantID: fmt.Sprintf("live-%d", time.Now().UnixNano())}
			a, e := store.Put(ctx, scope, []byte("pi-go cloud contract"), "text/plain")
			if e != nil {
				t.Fatal(e)
			}
			defer func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				if e := store.Delete(cleanup, scope, a); e != nil {
					t.Error(e)
				}
			}()
			got, e := store.Get(ctx, scope, a)
			if e != nil || string(got) != "pi-go cloud contract" {
				t.Fatalf("cloud round trip: %v", e)
			}
			resource, e := store.Resolve(ctx, scope, pi.ResourceRef{URI: a.URI, Version: a.Version})
			if e != nil || resource.Hash != a.Hash {
				t.Fatalf("cloud resource: %v", e)
			}
		})
	}
	if !configured {
		t.Fatal("CLOUD_LIVE=1 requires PI_GO_S3_BUCKET or PI_GO_OSS_BUCKET")
	}
}
