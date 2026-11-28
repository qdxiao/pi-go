package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type modelFunc func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error)

func (f modelFunc) Generate(c context.Context, r pi.ModelRequest, e func(string)) (pi.Message, error) {
	return f(c, r, e)
}

type executorFunc func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f executorFunc) Execute(c context.Context, t pi.ToolContext) (pi.ToolResult, error) {
	return f(c, t)
}

type policyFunc func(context.Context, pi.ToolContext) error

func (f policyFunc) Authorize(c context.Context, t pi.ToolContext) error { return f(c, t) }
func newRuntime(t *testing.T, c pi.Config) *pi.Runtime {
	t.Helper()
	r, e := pi.New(c)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func req() pi.Request {
	return pi.Request{ID: "foundation", Scope: pi.Scope{TenantID: "tenant"}, Metadata: map[string]string{"trace": "original"}, Messages: []pi.Message{{Role: pi.RoleUser, Content: "original"}}}
}
func answer(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
	return pi.Message{Role: pi.RoleAssistant, Content: "answer"}, nil
}
func toolRequest() pi.Request {
	r := req()
	r.Tools = []pi.Tool{{Name: "tool", Parameters: json.RawMessage(`{"type":"object"}`)}}
	return r
}
func toolModel(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
	if r.Messages[len(r.Messages)-1].Role == pi.RoleTool {
		return pi.Message{Role: pi.RoleAssistant, Content: "answer"}, nil
	}
	return pi.Message{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "stable", Name: "tool", Arguments: json.RawMessage(`{"key":"value"}`)}}}, nil
}

func TestStructuredErrorsPreserveCause(t *testing.T) {
	cause := errors.New("provider failure")
	store := memory.New()
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) { return pi.Message{}, cause })})
	s, err := r.Run(context.Background(), req())
	var classified *pi.RuntimeError
	if !errors.Is(err, cause) || !errors.Is(err, pi.ErrModel) || !errors.As(err, &classified) || classified.Kind != pi.KindModel || classified.RunID != "foundation" || s.Status != pi.RunInterrupted {
		t.Fatalf("snapshot=%+v error=%v class=%+v", s, err, classified)
	}
	// A fresh runtime may resume after provider recovery without losing input.
	s, err = newRuntime(t, pi.Config{Store: store, Model: modelFunc(answer)}).Resume(context.Background(), req().Scope, req().ID)
	if err != nil || s.Status != pi.RunCompleted {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestContextCancellationIsRecoverableInterruption(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store := memory.New()
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
		cancel()
		return pi.Message{}, context.Canceled
	})})
	s, err := r.Run(ctx, req())
	var classified *pi.RuntimeError
	if !errors.Is(err, context.Canceled) || !errors.As(err, &classified) || classified.Kind != pi.KindCanceled || s.Status != pi.RunInterrupted {
		t.Fatalf("%+v %v", s, err)
	}
	if _, err = newRuntime(t, pi.Config{Store: store, Model: modelFunc(answer)}).Resume(context.Background(), req().Scope, req().ID); err != nil {
		t.Fatal(err)
	}
}

func TestHookOrderAndDetachedInputs(t *testing.T) {
	var order []string
	store := memory.New()
	events := 0
	mutate := func(s pi.Snapshot) { s.Metadata["trace"] = "bad"; s.Messages[0].Content = "bad" }
	hooks := pi.Hooks{
		BeforeCommit: func(_ context.Context, s pi.Snapshot) error { mutate(s); return nil },
		AfterCommit:  func(_ context.Context, s pi.Snapshot) { mutate(s) },
		BeforeModel: func(_ context.Context, r pi.ModelRequest) error {
			order = append(order, "before_model")
			r.Metadata["trace"] = "bad"
			r.Messages[0].Content = "bad"
			r.Tools[0].Parameters[0] = '!'
			return nil
		},
		AfterModel: func(_ context.Context, r pi.ModelRequest, m pi.Message) error {
			order = append(order, "after_model")
			r.Metadata["trace"] = "bad"
			if len(m.ToolCalls) > 0 {
				m.ToolCalls[0].Arguments[0] = '!'
			}
			return nil
		},
		BeforeTool: func(_ context.Context, tc pi.ToolContext) error {
			order = append(order, "before_tool")
			tc.Metadata["trace"] = "bad"
			tc.Call.Arguments[0] = '!'
			return nil
		},
		AfterTool: func(_ context.Context, tc pi.ToolContext, _ pi.ToolResult) error {
			order = append(order, "after_tool")
			tc.Call.Arguments[0] = '!'
			return nil
		},
	}
	r := newRuntime(t, pi.Config{Store: store, Hooks: hooks,
		Policy: policyFunc(func(_ context.Context, tc pi.ToolContext) error {
			tc.Metadata["trace"] = "bad"
			tc.Call.Arguments[0] = '!'
			return nil
		}),
		Model: modelFunc(func(ctx context.Context, r pi.ModelRequest, e func(string)) (pi.Message, error) {
			if r.Metadata["trace"] != "original" || r.Messages[0].Content != "original" || !json.Valid(r.Tools[0].Parameters) {
				t.Fatal("hook mutated model input")
			}
			response, err := toolModel(ctx, r, e)
			r.Metadata["trace"] = "bad"
			r.Messages[0].Content = "bad"
			return response, err
		}),
		Executor: executorFunc(func(_ context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
			if tc.Metadata["trace"] != "original" || !json.Valid(tc.Call.Arguments) {
				t.Fatal("hook or policy mutated tool input")
			}
			tc.Call.Arguments[0] = '!'
			tc.Metadata["trace"] = "bad"
			return pi.ToolResult{Content: "result"}, nil
		}), Events: func(e pi.Event) {
			events++
			if e.Scope != req().Scope {
				t.Fatal("event scope missing")
			}
		},
	})
	s, err := r.Run(context.Background(), toolRequest())
	if err != nil {
		t.Fatal(err)
	}
	expected := []string{"before_model", "after_model", "before_tool", "after_tool", "before_model", "after_model"}
	if !reflect.DeepEqual(order, expected) || s.Messages[0].Content != "original" || s.Metadata["trace"] != "original" || events != 4 {
		t.Fatalf("order=%v state=%+v events=%d", order, s, events)
	}
}

func TestAfterToolHookFailureKeepsUnknownOutcome(t *testing.T) {
	store := memory.New()
	cause := errors.New("hook failed")
	count := 0
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(toolModel), Executor: executorFunc(func(context.Context, pi.ToolContext) (pi.ToolResult, error) {
		count++
		return pi.ToolResult{Content: "done remotely"}, nil
	}), Hooks: pi.Hooks{AfterTool: func(context.Context, pi.ToolContext, pi.ToolResult) error { return cause }}})
	s, err := r.Run(context.Background(), toolRequest())
	if !errors.Is(err, pi.ErrHook) || !errors.Is(err, cause) || s.Calls[0].Status != pi.ToolRunning || s.Status != pi.RunInterrupted {
		t.Fatalf("%+v %v", s, err)
	}
	s, err = r.Resume(context.Background(), req().Scope, req().ID)
	if !errors.Is(err, pi.ErrSuspended) || count != 1 || s.Status != pi.RunSuspended {
		t.Fatalf("%+v %v count=%d", s, err, count)
	}
}

func TestInputAndNilInterfaceValidation(t *testing.T) {
	var model modelFunc
	if _, err := pi.New(pi.Config{Store: memory.New(), Model: model}); !errors.Is(err, pi.ErrInvalidInput) {
		t.Fatal(err)
	}
	for _, msg := range []pi.Message{
		{Role: "unknown"},
		{Role: pi.RoleUser, Blocks: []pi.ContentBlock{{Type: pi.ContentText, Text: "requires version"}}},
		{Role: pi.RoleUser, Version: 9},
		{Role: pi.RoleTool, Content: "orphan", ToolCallID: "missing"},
		{Role: pi.RoleUser, Version: 1, Blocks: []pi.ContentBlock{{Type: pi.ContentImage}}},
	} {
		store := memory.New()
		r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(answer)})
		input := req()
		input.Messages = []pi.Message{msg}
		if _, err := r.Run(context.Background(), input); !errors.Is(err, pi.ErrInvalidInput) {
			t.Fatalf("accepted %+v: %v", msg, err)
		}
		if _, err := store.Load(context.Background(), input.Scope, input.ID); !errors.Is(err, pi.ErrNotFound) {
			t.Fatal("invalid input created state")
		}
	}
}

func TestVersionedBlocksCloneAndModelVisibility(t *testing.T) {
	input := req()
	input.Messages = []pi.Message{{Version: 1, Role: pi.RoleUser, Blocks: []pi.ContentBlock{{Type: pi.ContentText, Text: "describe"}, {Type: pi.ContentImage, Reference: &pi.Artifact{URI: "s3://tenant/image", Version: "immutable"}}}}}
	r := newRuntime(t, pi.Config{Store: memory.New(), Model: modelFunc(func(_ context.Context, request pi.ModelRequest, _ func(string)) (pi.Message, error) {
		if request.Messages[0].Blocks[1].Reference.URI != "s3://tenant/image" {
			t.Fatal("lost reference")
		}
		request.Messages[0].Blocks[1].Reference.URI = "changed"
		return pi.Message{Version: 1, Role: pi.RoleAssistant, Blocks: []pi.ContentBlock{{Type: pi.ContentText, Text: "answer"}}}, nil
	})})
	s, err := r.Run(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if s.Messages[0].Blocks[1].Reference.URI != "s3://tenant/image" || input.Messages[0].Blocks[1].Reference.URI != "s3://tenant/image" {
		t.Fatal("nested reference alias")
	}
	copy := s.Clone()
	copy.Messages[0].Blocks[1].Reference.URI = "changed again"
	if s.Messages[0].Blocks[1].Reference.URI != "s3://tenant/image" {
		t.Fatal("snapshot clone aliases reference")
	}
}

type corruptedStore struct {
	pi.StateStore
	corrupt func(*pi.Snapshot)
}

func (s corruptedStore) Load(ctx context.Context, scope pi.Scope, id string) (pi.Snapshot, error) {
	v, e := s.StateStore.Load(ctx, scope, id)
	s.corrupt(&v)
	return v, e
}
func TestCorruptAndFutureSnapshotsNeverReachModel(t *testing.T) {
	for _, corrupt := range []func(*pi.Snapshot){func(s *pi.Snapshot) { s.Version = 9 }, func(s *pi.Snapshot) { s.ID = "another" }, func(s *pi.Snapshot) { s.Status = "unknown" }, func(s *pi.Snapshot) {
		s.Messages[0].ToolCalls = []pi.ToolCall{{ID: "x", Name: "tool", Arguments: json.RawMessage(`invalid`)}}
	}} {
		store := memory.New()
		s := pi.Snapshot{Version: pi.CurrentSnapshotVersion, ID: req().ID, Scope: req().Scope, Status: pi.RunReady, MaxTurns: 20, Messages: req().Messages}
		if err := store.Create(context.Background(), s); err != nil {
			t.Fatal(err)
		}
		r := newRuntime(t, pi.Config{Store: corruptedStore{store, corrupt}, Model: modelFunc(func(context.Context, pi.ModelRequest, func(string)) (pi.Message, error) {
			t.Fatal("model called on invalid state")
			return pi.Message{}, nil
		})})
		if _, err := r.Resume(context.Background(), s.Scope, s.ID); !errors.Is(err, pi.ErrInvalidState) {
			t.Fatal(err)
		}
		lease, err := store.Acquire(context.Background(), s.Scope, s.ID)
		if err != nil {
			t.Fatal("invalid snapshot leaked lease")
		}
		_ = store.Release(context.Background(), s.Scope, s.ID, lease)
	}
}

func TestLegacyEnvelopeUpgradeAndTerminalStates(t *testing.T) {
	ctx := context.Background()
	store := memory.New()
	s := pi.Snapshot{ID: req().ID, Scope: req().Scope, Status: pi.RunReady, MaxTurns: 1, Messages: req().Messages}
	if err := store.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	r := newRuntime(t, pi.Config{Store: store, Model: modelFunc(answer)})
	result, err := r.Resume(ctx, s.Scope, s.ID)
	if err != nil || result.Version != pi.CurrentSnapshotVersion || result.Status != pi.RunCompleted {
		t.Fatalf("%+v %v", result, err)
	}
	for _, state := range []pi.RunStatus{pi.RunFailed, pi.RunCanceled} {
		store := memory.New()
		s.Version = pi.CurrentSnapshotVersion
		s.Status = state
		if err := store.Create(ctx, s); err != nil {
			t.Fatal(err)
		}
		if _, err := newRuntime(t, pi.Config{Store: store, Model: modelFunc(answer)}).Resume(ctx, s.Scope, s.ID); !errors.Is(err, pi.ErrTerminal) {
			t.Fatal(err)
		}
	}
}

func TestImmutableHistoryAndConfiguration(t *testing.T) {
	before := pi.Snapshot{Version: pi.CurrentSnapshotVersion, ID: "r", Status: pi.RunReady, MaxTurns: 2, Messages: []pi.Message{{Role: pi.RoleUser, Content: "original"}}, Metadata: map[string]string{"key": "original"}}
	for _, change := range []func(*pi.Snapshot){func(s *pi.Snapshot) { s.Messages[0].Content = "rewritten" }, func(s *pi.Snapshot) { s.Metadata["key"] = "different" }, func(s *pi.Snapshot) { s.MaxTurns++ }, func(s *pi.Snapshot) { s.Scope.TenantID = "different" }, func(s *pi.Snapshot) { s.Version = 0 }} {
		after := before.Clone()
		after.Status = pi.RunInterrupted
		change(&after)
		if err := pi.ValidateTransition(before, after); err == nil {
			t.Fatal("accepted mutation")
		}
	}
	if pi.CanTransitionRun(pi.RunCompleted, pi.RunRunning) || pi.CanTransitionTool(pi.ToolDone, pi.ToolRunning) || pi.CanTransitionTool(pi.ToolPending, pi.ToolDone) {
		t.Fatal("illegal transition")
	}
}
