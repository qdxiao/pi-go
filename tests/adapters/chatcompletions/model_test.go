package chatcompletions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	chat "github.com/qdxiao/pi-go/adapters/chatcompletions"
	"github.com/qdxiao/pi-go/memory"
)

func frame(w http.ResponseWriter, v any) {
	data, _ := json.Marshal(v)
	fmt.Fprintf(w, "data: %s\n\n", data)
}
func chunk(delta any, finish any) map[string]any {
	return map[string]any{"id": "response", "model": "fixture-model", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}}
}
func terminal(w http.ResponseWriter, text string) {
	frame(w, chunk(map[string]any{"role": "assistant", "content": text}, "stop"))
	fmt.Fprint(w, "data: [DONE]\n\n")
}

type executorFunc func(context.Context, pi.ToolContext) (pi.ToolResult, error)

func (f executorFunc) Execute(c context.Context, t pi.ToolContext) (pi.ToolResult, error) {
	return f(c, t)
}

func TestStreamingToolAssemblyReasoningUsageAndRuntime(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	var executions atomic.Int32
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tenant-key" {
			t.Error("credential resolver not applied")
		}
		var body map[string]json.RawMessage
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
		}
		if string(body["stream"]) != "true" || string(body["max_tokens"]) != "200" {
			t.Error("options ignored")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if calls.Add(1) == 1 {
			frame(w, chunk(map[string]any{"role": "assistant", "reasoning_content": "opaque reasoning", "tool_calls": []any{map[string]any{"index": 0, "id": "call-1", "type": "function", "function": map[string]string{"name": "lookup", "arguments": "{\"id\":"}}}}, nil))
			w.(http.Flusher).Flush()
			close(started)
			<-release
			frame(w, chunk(map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]string{"arguments": "\"123\"}"}}}}, "tool_calls"))
			frame(w, map[string]any{"choices": []any{}, "usage": map[string]int{"prompt_tokens": 10, "completion_tokens": 2, "total_tokens": 12}})
			fmt.Fprint(w, "data: [DONE]\n\n")
		} else {
			var wire []map[string]any
			if e := json.Unmarshal(body["messages"], &wire); e != nil {
				t.Error(e)
			}
			found := false
			for _, m := range wire {
				if m["role"] == "assistant" && m["reasoning_content"] == "opaque reasoning" {
					found = true
				}
			}
			if !found {
				t.Error("reasoning not replayed for tool round")
			}
			frame(w, chunk(map[string]any{"role": "assistant", "content": "done"}, "stop"))
			frame(w, map[string]any{"choices": []any{}, "usage": map[string]int{"prompt_tokens": 12, "completion_tokens": 3, "total_tokens": 15}})
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
	}))
	defer server.Close()
	model, e := chat.NewDeepSeek(chat.Options{BaseURL: server.URL, AllowHTTP: true, Model: "fixture", Streaming: true, MaxOutputTokens: 200, Credentials: func(_ context.Context, s pi.Scope) (string, error) {
		if s.TenantID != "tenant" {
			t.Error("missing scope")
		}
		return "tenant-key", nil
	}, Extra: map[string]json.RawMessage{"thinking": json.RawMessage(`{"type":"enabled"}`)}})
	if e != nil {
		t.Fatal(e)
	}
	var mu sync.Mutex
	var events []pi.Event
	runtime, e := pi.New(pi.Config{Store: memory.New(), Model: model, Executor: executorFunc(func(_ context.Context, tctx pi.ToolContext) (pi.ToolResult, error) {
		executions.Add(1)
		if string(tctx.Call.Arguments) != `{"id":"123"}` {
			t.Error(tctx.Call)
		}
		return pi.ToolResult{Content: "result"}, nil
	}), Events: func(e pi.Event) { mu.Lock(); events = append(events, e); mu.Unlock() }})
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan struct {
		value pi.Snapshot
		err   error
	}, 1)
	go func() {
		v, e := runtime.Run(ctx, pi.Request{ID: "run", Scope: pi.Scope{TenantID: "tenant"}, Messages: []pi.Message{{Role: pi.RoleUser, Content: "lookup"}}, Tools: []pi.Tool{{Name: "lookup", Parameters: json.RawMessage(`{"type":"object"}`)}}})
		done <- struct {
			value pi.Snapshot
			err   error
		}{v, e}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if executions.Load() != 0 {
		t.Fatal("partial tool executed")
	}
	close(release)
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	u, unknown := result.value.KnownUsage()
	if u.Total() != 27 || unknown != 0 || executions.Load() != 1 || result.value.Messages[1].Reasoning != "opaque reasoning" {
		t.Fatalf("usage=%+v unknown=%d snapshot=%+v", u, unknown, result.value)
	}
	mu.Lock()
	defer mu.Unlock()
	partial := false
	for _, e := range events {
		if e.ModelDelta != nil && e.ModelDelta.Kind == pi.DeltaTool {
			partial = true
		}
	}
	if !partial {
		t.Fatal("no structured tool deltas")
	}
}

func TestMistralOptionsAndResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Error(r.URL.Path)
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["thinking"]; ok {
			t.Error("DeepSeek option leaked to second provider")
		}
		fmt.Fprint(w, `{"id":"mistral-fixture","model":"mistral-fixture","choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"answer"}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":1,"total_tokens":4}}`)
	}))
	defer server.Close()
	model, e := chat.NewMistral(chat.Options{BaseURL: server.URL + "/v1", AllowHTTP: true, APIKey: "key", Model: "fixture", MaxOutputTokens: 10})
	if e != nil {
		t.Fatal(e)
	}
	result, e := model.Generate(context.Background(), pi.ModelRequest{Messages: []pi.Message{{Role: pi.RoleUser, Content: "hi"}}}, nil)
	if e != nil || result.Content != "answer" || result.Model.Provider != "mistral" || result.Usage.Total() != 4 {
		t.Fatal(result, e)
	}
}

func TestRetriesAndRedactedHTTPFailure(t *testing.T) {
	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(503)
			fmt.Fprint(w, "private-response")
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	m, e := chat.NewDeepSeek(chat.Options{BaseURL: server.URL, AllowHTTP: true, APIKey: "key", Model: "fixture", MaxAttempts: 2, RetryDelay: time.Millisecond})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Generate(context.Background(), pi.ModelRequest{Messages: []pi.Message{{Role: pi.RoleUser, Content: "hi"}}}, nil); e != nil || attempts.Load() != 2 {
		t.Fatal(e, attempts.Load())
	}
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401); fmt.Fprint(w, "secret-body") }))
	defer failed.Close()
	m, _ = chat.NewDeepSeek(chat.Options{BaseURL: failed.URL, AllowHTTP: true, APIKey: "secret-key", Model: "fixture"})
	_, e = m.Generate(context.Background(), pi.ModelRequest{Messages: []pi.Message{{Role: pi.RoleUser, Content: "hi"}}}, nil)
	var status *chat.APIError
	if !errors.As(e, &status) || status.Status != 401 || strings.Contains(e.Error(), "secret") {
		t.Fatal(e)
	}
}

func TestTruncatedStreamKeepsPreparedRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		frame(w, chunk(map[string]any{"role": "assistant", "content": "partial"}, nil))
	}))
	defer server.Close()
	m, _ := chat.NewDeepSeek(chat.Options{BaseURL: server.URL, AllowHTTP: true, APIKey: "key", Model: "fixture", Streaming: true})
	r, _ := pi.New(pi.Config{Model: m, Store: memory.New()})
	snapshot, e := r.Run(context.Background(), pi.Request{ID: "truncated", Messages: []pi.Message{{Role: pi.RoleUser, Content: "hi"}}})
	if !errors.Is(e, chat.ErrTruncated) || snapshot.Prepared == nil || snapshot.Status != pi.RunInterrupted || len(snapshot.Messages) != 1 {
		t.Fatal(snapshot, e)
	}
}

type mediaFunc func(context.Context, pi.Scope, pi.Artifact) (chat.Media, error)

func (f mediaFunc) Resolve(c context.Context, s pi.Scope, a pi.Artifact) (chat.Media, error) {
	return f(c, s, a)
}
func TestExplicitMediaResolverAndCapabilities(t *testing.T) {
	var received atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Store(true)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		data, _ := json.Marshal(body)
		if !strings.Contains(string(data), "data:image/png;base64,fixture") {
			t.Error("resolved media missing")
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"image"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	opts := chat.Options{BaseURL: server.URL, AllowHTTP: true, APIKey: "key", Model: "fixture", Capabilities: pi.ModelCapabilities{Images: true}, Media: mediaFunc(func(_ context.Context, s pi.Scope, a pi.Artifact) (chat.Media, error) {
		if s.TenantID != "tenant" || a.Version != "v1" {
			t.Error("media scope/version lost")
		}
		return chat.Media{URL: "data:image/png;base64,fixture"}, nil
	})}
	r := pi.ModelRequest{Scope: pi.Scope{TenantID: "tenant"}, Messages: []pi.Message{{Version: 1, Role: pi.RoleUser, Blocks: []pi.ContentBlock{{Type: pi.ContentImage, Reference: &pi.Artifact{URI: "s3://image", Version: "v1"}}}}}}
	m, e := chat.NewDeepSeek(opts)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.Generate(context.Background(), r, nil); e != nil || !received.Load() {
		t.Fatal(e)
	}
	opts.Capabilities.Images = false
	m, _ = chat.NewDeepSeek(opts)
	received.Store(false)
	if _, e = m.Generate(context.Background(), r, nil); !errors.Is(e, pi.ErrUnsupported) || received.Load() {
		t.Fatal("unsupported media sent", e)
	}
}
