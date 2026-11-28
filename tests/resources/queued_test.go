package resources_test

import (
	"context"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

func TestQueuedManifestCopiedAndAttachmentAdmitted(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{TenantID: "queue"}
	store := memory.New()
	sessions, _ := pi.NewSessions(store)
	if _, e := sessions.Create(ctx, scope, "s"); e != nil {
		t.Fatal(e)
	}
	manifest := &pi.ResourceManifest{Version: 1, Entries: []pi.ManifestEntry{{ID: "image", Kind: pi.ResourceAttachment, Ref: pi.ResourceRef{URI: "s3://bucket/image", Version: "1"}, Hash: pi.ContentHash([]byte("image")), ContentType: "image/png"}}}
	req := pi.Request{ID: "queued", Messages: []pi.Message{{Role: pi.RoleUser, Content: "describe"}}, Manifest: manifest, ResourceVariables: map[string]string{"k": "original"}}
	if e := sessions.Enqueue(ctx, scope, "s", "main", "input", req); e != nil {
		t.Fatal(e)
	}
	manifest.Entries[0].Hash = "mutated"
	req.ResourceVariables["k"] = "changed"
	r, e := pi.New(pi.Config{Store: store, Model: modelFunc(func(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
		if len(r.Messages[0].Blocks) != 1 {
			t.Fatal("queued artifact missing")
		}
		return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
	})})
	if e != nil {
		t.Fatal(e)
	}
	s, e := r.RunNext(ctx, scope, "s", "main")
	if e != nil || s.Status != pi.RunCompleted || s.ResourceVariables["k"] != "original" {
		t.Fatalf("status=%s %v", s.Status, e)
	}
}
