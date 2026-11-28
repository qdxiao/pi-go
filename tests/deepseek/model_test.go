package deepseek

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	pi "github.com/qdxiao/pi-go"
)

func TestFunctionCallWireFormat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("invalid request")
		}
		var req struct {
			Messages []wireMessage     `json:"messages"`
			Tools    []wireTool        `json:"tools"`
			Thinking map[string]string `json:"thinking"`
			Stream   bool              `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if len(req.Messages) != 4 || req.Messages[0].Role != "system" || req.Messages[2].Calls[0].Function.Arguments != "{}" || req.Messages[3].CallID != "one" || len(req.Tools) != 1 || req.Thinking["type"] != "disabled" || req.Stream {
			t.Errorf("bad payload: %+v", req)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","content":null,"tool_calls":[{"id":"next","type":"function","function":{"name":"submit_analysis","arguments":"{}"}}]}}]}`))
	}))
	defer server.Close()
	m, err := New(server.URL, "test-key", "test-model", nil)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := m.Generate(context.Background(), pi.ModelRequest{Instructions: "system", Messages: []pi.Message{{Role: "user", Content: "input"}, {Role: "assistant", ToolCalls: []pi.ToolCall{{ID: "one", Name: "submit_analysis", Arguments: json.RawMessage(`{}`)}}}, {Role: "tool", ToolCallID: "one", Content: "accepted"}}, Tools: []pi.Tool{{Name: "submit_analysis", Parameters: json.RawMessage(`{"type":"object"}`)}}}, nil)
	if err != nil || len(msg.ToolCalls) != 1 || msg.ToolCalls[0].ID != "next" {
		t.Fatalf("%+v %v", msg, err)
	}
}

func TestHTTPFailuresDoNotExposeBody(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		_, _ = w.Write([]byte("sensitive-response"))
	}))
	defer s.Close()
	m, _ := New(s.URL, "secret-key", "model", nil)
	_, err := m.Generate(context.Background(), pi.ModelRequest{}, nil)
	if err == nil || !strings.Contains(err.Error(), "429") || strings.Contains(err.Error(), "sensitive") || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
}

func TestTruncatedGenerationRejected(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"partial"}}]}`))
	}))
	defer s.Close()
	m, _ := New(s.URL, "key", "model", nil)
	if _, err := m.Generate(context.Background(), pi.ModelRequest{}, nil); err == nil {
		t.Fatal("accepted truncation")
	}
}

func TestUnsupportedBlocksAreNotSilentlyDropped(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unsupported content reached provider")
		w.WriteHeader(500)
	}))
	defer s.Close()
	m, _ := New(s.URL, "key", "model", nil)
	_, err := m.Generate(context.Background(), pi.ModelRequest{Messages: []pi.Message{{Version: 1, Role: pi.RoleUser, Blocks: []pi.ContentBlock{{Type: pi.ContentImage, Reference: &pi.Artifact{URI: "s3://image"}}}}}}, nil)
	if !errors.Is(err, pi.ErrUnsupported) {
		t.Fatal(err)
	}
}
