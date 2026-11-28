package mcphttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	mcp "github.com/qdxiao/pi-go/adapters/mcphttp"
)

type service struct {
	t           *testing.T
	mu          sync.Mutex
	sessions    map[string]string
	initialized map[string]bool
	next        int
	calls       atomic.Int32
	cancels     atomic.Int32
	deletes     atomic.Int32
	mode        atomic.Int32
	pendingID   json.RawMessage
	schema      atomic.Int32
}

func (s *service) serve(w http.ResponseWriter, r *http.Request) {
	tenant := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if tenant == "" {
		s.t.Error("missing scoped auth")
		w.WriteHeader(401)
		return
	}
	var req struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if r.Method == http.MethodPost {
		if e := json.NewDecoder(r.Body).Decode(&req); e != nil {
			s.t.Error(e)
			w.WriteHeader(400)
			return
		}
	}
	if !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		s.t.Error("missing SSE accept")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reply := func(result any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}
	if req.Method == "initialize" {
		s.next++
		id := fmt.Sprintf("session-%d", s.next)
		s.sessions[id] = tenant
		w.Header().Set("Mcp-Session-Id", id)
		var params struct {
			Capabilities map[string]json.RawMessage `json:"capabilities"`
		}
		_ = json.Unmarshal(req.Params, &params)
		if len(params.Capabilities) != 0 {
			s.t.Error("advertised local capabilities")
		}
		reply(map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{"tools": map[string]any{}}, "serverInfo": map[string]string{"name": "test", "version": "1"}})
		return
	}
	session := r.Header.Get("Mcp-Session-Id")
	if s.sessions[session] != tenant {
		w.WriteHeader(404)
		return
	}
	if r.Header.Get("Mcp-Protocol-Version") != "2025-11-25" {
		s.t.Error("missing negotiated protocol")
	}
	if r.Method == http.MethodDelete {
		delete(s.sessions, session)
		s.deletes.Add(1)
		w.WriteHeader(204)
		return
	}
	if r.Method == http.MethodGet {
		if r.Header.Get("Last-Event-Id") != "cursor-1" {
			s.t.Error("wrong resume cursor")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "id: cursor-2\ndata: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"resumed\"}]}}\n\n", s.pendingID)
		return
	}
	switch req.Method {
	case "notifications/initialized":
		if len(req.Params) > 0 {
			s.t.Error("parameterless initialized notification must omit params")
		}
		s.initialized[session] = true
		w.WriteHeader(202)
	case "notifications/cancelled":
		s.cancels.Add(1)
		w.WriteHeader(202)
	case "tools/list":
		if !s.initialized[session] {
			s.t.Error("tools before initialized")
		}
		var params map[string]string
		_ = json.Unmarshal(req.Params, &params)
		if params["cursor"] == "page2" {
			reply(map[string]any{"tools": []any{}})
			return
		}
		schema := map[string]any{"type": "object"}
		if s.schema.Load() != 0 {
			schema["required"] = []string{"new"}
		}
		reply(map[string]any{"tools": []any{map[string]any{"name": "order", "inputSchema": schema}}, "nextCursor": "page2"})
	case "tools/call":
		s.calls.Add(1)
		var params struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		}
		_ = json.Unmarshal(req.Params, &params)
		if string(params.Meta["pi-go/call-id"]) != `"stable-call"` {
			s.t.Error("stable call id not propagated")
		}
		switch s.mode.Load() {
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			s.pendingID = append(json.RawMessage(nil), req.ID...)
			fmt.Fprint(w, "id: cursor-1\nretry: 1\ndata:\n\n")
		case 2:
			delete(s.sessions, session)
			w.WriteHeader(404)
		case 3:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, ": waiting\n\n")
			w.(http.Flusher).Flush()
			s.mu.Unlock()
			<-r.Context().Done()
			s.mu.Lock()
		default:
			reply(map[string]any{"content": []any{map[string]string{"type": "text", "text": "created"}}, "structuredContent": map[string]int{"id": 123}})
		}
	default:
		if len(req.ID) > 0 {
			s.t.Error("unexpected request")
		}
		w.WriteHeader(202)
	}
}
func newService(t *testing.T) (*service, *httptest.Server) {
	s := &service{t: t, sessions: map[string]string{}, initialized: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(server.Close)
	return s, server
}
func client(t *testing.T, url string, resume int) *mcp.Client {
	t.Helper()
	c, e := mcp.New(mcp.Options{Endpoint: url, Prefix: "erp_", ServerVersion: "deployment-1", AllowHTTP: true, ResumeAttempts: resume, Headers: func(_ context.Context, s pi.Scope) (http.Header, error) {
		return http.Header{"Authorization": []string{"Bearer " + s.TenantID}}, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func tc(t *testing.T, c *mcp.Client, scope pi.Scope) pi.ToolContext {
	t.Helper()
	tools, e := c.Tools(context.Background(), scope)
	if e != nil || len(tools) != 1 {
		t.Fatalf("tools=%v err=%v", tools, e)
	}
	return pi.ToolContext{Scope: scope, RunID: "run", Fence: 3, Call: pi.ToolCall{ID: "stable-call", Name: tools[0].Name, Arguments: json.RawMessage(`{}`)}, Definition: tools[0]}
}
func TestLifecycleScopePaginationAndCleanup(t *testing.T) {
	s, server := newService(t)
	c := client(t, server.URL, 0)
	for _, tenant := range []string{"a", "b"} {
		scope := pi.Scope{TenantID: tenant}
		result, e := c.Execute(context.Background(), tc(t, c, scope))
		if e != nil || result.IsError || !strings.Contains(result.Content, "structuredContent") {
			t.Fatalf("%+v %v", result, e)
		}
		if e = c.Close(context.Background(), scope); e != nil {
			t.Fatal(e)
		}
	}
	if s.calls.Load() != 2 || s.deletes.Load() != 2 || s.next != 2 {
		t.Fatalf("calls=%d deletes=%d init=%d", s.calls.Load(), s.deletes.Load(), s.next)
	}
}
func TestResumeSSEWithoutRepeatingPost(t *testing.T) {
	s, server := newService(t)
	s.mode.Store(1)
	c := client(t, server.URL, 2)
	result, e := c.Execute(context.Background(), tc(t, c, pi.Scope{TenantID: "a"}))
	if e != nil || !strings.Contains(result.Content, "resumed") || s.calls.Load() != 1 {
		t.Fatalf("%+v calls=%d %v", result, s.calls.Load(), e)
	}
}
func TestUnknownDisconnectAndExpiredSessionNoAutomaticCallRetry(t *testing.T) {
	for _, mode := range []int32{1, 2} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			s, server := newService(t)
			c := client(t, server.URL, 0)
			call := tc(t, c, pi.Scope{TenantID: "a"})
			s.mode.Store(mode)
			_, e := c.Execute(context.Background(), call)
			if mode == 1 && !errors.Is(e, io.ErrUnexpectedEOF) || mode == 2 && !errors.Is(e, mcp.ErrSessionExpired) || s.calls.Load() != 1 {
				t.Fatalf("calls=%d %v", s.calls.Load(), e)
			}
			if mode == 2 {
				if _, e = c.Tools(context.Background(), call.Scope); e != nil {
					t.Fatal(e)
				}
				if s.next != 2 || s.calls.Load() != 1 {
					t.Fatal("reconnect repeated tool")
				}
			}
		})
	}
}
func TestCancellationNotification(t *testing.T) {
	s, server := newService(t)
	c := client(t, server.URL, 0)
	call := tc(t, c, pi.Scope{TenantID: "a"})
	s.mode.Store(3)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, e := c.Execute(ctx, call)
	if !errors.Is(e, context.DeadlineExceeded) || s.cancels.Load() != 1 || s.calls.Load() != 1 {
		t.Fatalf("cancels=%d calls=%d %v", s.cancels.Load(), s.calls.Load(), e)
	}
}
func TestSchemaDriftRejectsBeforeRemoteAction(t *testing.T) {
	s, server := newService(t)
	c := client(t, server.URL, 0)
	call := tc(t, c, pi.Scope{TenantID: "a"})
	s.schema.Store(1)
	result, e := c.Execute(context.Background(), call)
	if e != nil || !result.IsError || s.calls.Load() != 0 {
		t.Fatalf("%+v calls=%d %v", result, s.calls.Load(), e)
	}
}
func TestHostEndpointValidation(t *testing.T) {
	for _, endpoint := range []string{"file:///tmp/x", "http://example.com/mcp", "stdio://server", "https://user:pass@example.com/mcp"} {
		if _, e := mcp.New(mcp.Options{Endpoint: endpoint, Prefix: "x_", ServerVersion: "1"}); e == nil {
			t.Fatalf("accepted %s", endpoint)
		}
	}
}
func TestLiveRemoteMCP(t *testing.T) {
	if os.Getenv("MCP_LIVE") != "1" {
		t.Skip("set MCP_LIVE=1 and MCP_ENDPOINT to test an actual remote service")
	}
	c, e := mcp.New(mcp.Options{Endpoint: os.Getenv("MCP_ENDPOINT"), Prefix: "live_", ServerVersion: "live-test", Headers: func(context.Context, pi.Scope) (http.Header, error) {
		return http.Header{"Authorization": []string{"Bearer " + os.Getenv("MCP_TOKEN")}}, nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scope := pi.Scope{TenantID: "live-test"}
	defer c.Close(context.Background(), scope)
	tools, e := c.Tools(ctx, scope)
	if e != nil {
		t.Fatal(e)
	}
	if len(tools) == 0 {
		t.Fatal("remote service exposes no synchronous tools")
	}
	// Discovery only: no unreviewed business action is invoked by the live test.
}
