package resources_test

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type modelFunc func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error)

func (f modelFunc) Generate(c context.Context, r pi.ModelRequest, e func(string)) (pi.Message, error) {
	return f(c, r, e)
}

type resolverFunc func(context.Context, pi.Scope, pi.ResourceRef) (pi.Resource, error)

func (f resolverFunc) Resolve(c context.Context, s pi.Scope, r pi.ResourceRef) (pi.Resource, error) {
	return f(c, s, r)
}
func TestManifestOrderSelectionTemplatesAndPinnedRestore(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{TenantID: "t"}
	resources := memory.NewResources()
	var entries []pi.ManifestEntry
	for _, item := range []struct {
		id, text string
		kind     pi.ResourceKind
		priority int
	}{{"base", "base", pi.ResourceInstruction, 0}, {"tenant", "tenant", pi.ResourceInstruction, 10}, {"selected", "skill", pi.ResourceSkill, 20}, {"unused", "never", pi.ResourceSkill, 30}, {"prompt", "hello {{name}}", pi.ResourcePrompt, 40}} {
		r, e := resources.Put(ctx, scope, pi.Resource{Ref: pi.ResourceRef{URI: "oss://bucket/" + item.id, Version: "1"}, Content: item.text})
		if e != nil {
			t.Fatal(e)
		}
		entries = append(entries, pi.ManifestEntry{ID: item.id, Kind: item.kind, Priority: item.priority, Ref: r.Ref, Hash: r.Hash, RequiredTools: []string{"not-authorized"}})
	}
	manifest := &pi.ResourceManifest{Version: 1, Entries: entries}
	if len(manifest.Skills()) != 2 {
		t.Fatal("skill metadata discovery")
	}
	var actual string
	attempts := 0
	store := memory.New()
	cfg := pi.Config{Store: store, Resources: resources, Model: modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		actual = r.Instructions
		attempts++
		if len(r.Tools) != 0 {
			return pi.Message{}, errors.New("Skill granted tools")
		}
		if attempts == 1 {
			return pi.Message{}, errors.New("model interrupted")
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
	})}
	r, e := pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	req := pi.Request{ID: "manifest", Scope: scope, Manifest: manifest, SelectedSkills: []string{"selected"}, ResourceVariables: map[string]string{"name": "world"}, Messages: []pi.Message{{Role: pi.RoleUser, Content: "start"}}}
	s, e := r.Run(ctx, req)
	if e == nil || actual != "\n\nbase\n\ntenant\n\nskill\n\nhello world" || len(s.Resources) != 4 {
		t.Fatalf("instructions=%q resources=%d err=%v", actual, len(s.Resources), e)
	}
	manifest.Entries[0].Hash = "mutated"
	req.ResourceVariables["name"] = "changed"
	cfg.Resources = nil
	r, e = pi.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	s, e = r.Resume(ctx, scope, req.ID)
	if e != nil || s.Status != pi.RunCompleted || strings.Contains(actual, "changed") {
		t.Fatalf("%s %q %v", s.Status, actual, e)
	}
	if _, e = resources.Resolve(ctx, pi.Scope{TenantID: "other"}, entries[0].Ref); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal("cross tenant resources")
	}
}
func TestManifestFailureAndExplicitVariables(t *testing.T) {
	for _, source := range []string{"{{missing}}", "{{call .Read}}", "{{broken"} {
		if _, e := pi.RenderPrompt(source, map[string]string{}, 100); e == nil {
			t.Fatal(source)
		}
	}
	if _, e := pi.RenderPrompt("{{v}}", map[string]string{"v": "too long"}, 2); !errors.Is(e, pi.ErrBudget) {
		t.Fatal(e)
	}
	manifest := &pi.ResourceManifest{Version: 1, Entries: []pi.ManifestEntry{{ID: "a", Kind: pi.ResourceInstruction, Ref: pi.ResourceRef{URI: "s3://bucket/doc", Version: "1"}, Hash: pi.ContentHash([]byte("expected"))}}}
	calls := 0
	r, e := pi.New(pi.Config{Store: memory.New(), Resources: resolverFunc(func(_ context.Context, _ pi.Scope, ref pi.ResourceRef) (pi.Resource, error) {
		return pi.Resource{Ref: ref, Content: "tampered"}, nil
	}), Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
		calls++
		return pi.Message{}, nil
	})})
	if e != nil {
		t.Fatal(e)
	}
	s, e := r.Run(context.Background(), pi.Request{ID: "hash", Manifest: manifest})
	if e == nil || calls != 0 || s.ResourcesReady || len(s.Resources) > 0 {
		t.Fatalf("partial resource commit: %+v %v", s, e)
	}
}
func TestAttachmentReferenceAndLifecycle(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{TenantID: "a"}
	artifacts, e := memory.NewArtifacts(1 << 20)
	if e != nil {
		t.Fatal(e)
	}
	data := strings.Repeat("x", 128<<10)
	a, e := artifacts.PutStream(ctx, scope, strings.NewReader(data), pi.ArtifactOptions{ContentType: "image/png", Size: -1, ExpiresAt: time.Now().Add(time.Hour)})
	if e != nil {
		t.Fatal(e)
	}
	read, e := artifacts.Open(ctx, scope, a)
	if e != nil {
		t.Fatal(e)
	}
	got, e := io.ReadAll(read.Body)
	read.Body.Close()
	if e != nil || string(got) != data {
		t.Fatal(e)
	}
	if _, e = artifacts.Open(ctx, pi.Scope{TenantID: "b"}, a); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal("cross tenant artifact")
	}
	seen := false
	r, e := pi.New(pi.Config{Store: memory.New(), Model: modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		seen = true
		msg := r.Messages[0]
		if msg.Blocks[0].Reference.URI != a.URI || strings.Contains(msg.Content, data) {
			t.Fatal("artifact body entered context")
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
	})})
	if e != nil {
		t.Fatal(e)
	}
	_, e = r.Run(ctx, pi.Request{ID: "attachment", Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: "describe"}}, Manifest: &pi.ResourceManifest{Version: 1, Entries: []pi.ManifestEntry{{ID: "image", Kind: pi.ResourceAttachment, Ref: pi.ResourceRef{URI: a.URI, Version: a.Version}, Hash: a.Hash, ContentType: a.ContentType}}}})
	if e != nil || !seen {
		t.Fatal(e)
	}
	if e = artifacts.Delete(ctx, scope, a); e != nil {
		t.Fatal(e)
	}
	if _, e = artifacts.Open(ctx, scope, a); !errors.Is(e, pi.ErrNotFound) {
		t.Fatal(e)
	}
}
func TestStreamBoundsHashAndCancel(t *testing.T) {
	store, _ := memory.NewArtifacts(4)
	if _, e := store.PutStream(context.Background(), pi.Scope{}, strings.NewReader("12345"), pi.ArtifactOptions{ContentType: "text/plain", Size: -1}); !errors.Is(e, pi.ErrBudget) {
		t.Fatal(e)
	}
	r, e := pi.NewVerifiedArtifactReader(context.Background(), io.NopCloser(strings.NewReader("wrong")), pi.Artifact{Hash: pi.ContentHash([]byte("right"))}, 10)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = io.ReadAll(r); !errors.Is(e, pi.ErrInvalidState) {
		t.Fatal(e)
	}
	r.Close()
	ctx, cancel := context.WithCancel(context.Background())
	r, e = pi.NewVerifiedArtifactReader(ctx, io.NopCloser(strings.NewReader("data")), pi.Artifact{}, 10)
	if e != nil {
		t.Fatal(e)
	}
	cancel()
	if _, e = io.ReadAll(r); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	r.Close()
}
