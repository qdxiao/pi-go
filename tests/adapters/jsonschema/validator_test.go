package jsonschema_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	pi "github.com/qdxiao/pi-go"
	schema "github.com/qdxiao/pi-go/adapters/jsonschema"
	"github.com/qdxiao/pi-go/memory"
)

func TestDraft2020AndNumbers(t *testing.T) {
	v := schema.New(nil)
	tc := pi.ToolContext{Scope: pi.Scope{TenantID: "a"}, Definition: pi.Tool{Name: "f", Version: "v1", Parameters: json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","minimum":9007199254740993},"items":{"type":"array","prefixItems":[{"const":"head"}],"items":false}},"required":["n","items"],"additionalProperties":false}`)}}
	for _, item := range []struct {
		args  string
		valid bool
	}{{`{"n":9007199254740993,"items":["head"]}`, true}, {`{"n":9007199254740992,"items":["head"]}`, false}, {`{"n":9007199254740993,"items":["head","tail"]}`, false}, {`{"n":9007199254740993,"n":0,"items":["head"]}`, false}} {
		tc.Call.Arguments = json.RawMessage(item.args)
		e := v.Validate(context.Background(), tc)
		if (e == nil) != item.valid {
			t.Fatalf("%s: %v", item.args, e)
		}
		if !item.valid && !errors.Is(e, pi.ErrInvalidInput) {
			t.Fatal(e)
		}
	}
}
func TestExternalSchemaExplicitScopedLoader(t *testing.T) {
	tool := pi.Tool{Name: "f", Version: "v", Parameters: json.RawMessage(`{"$ref":"https://schemas.example/input"}`)}
	if e := schema.New(nil).ValidateSchema(context.Background(), pi.Scope{}, tool); e == nil || errors.Is(e, pi.ErrInvalidInput) {
		t.Fatalf("schema infrastructure treated as known argument error: %v", e)
	}
	v := schema.New(func(_ context.Context, s pi.Scope, uri string) (io.ReadCloser, error) {
		if uri != "https://schemas.example/input" {
			t.Fatal(uri)
		}
		return io.NopCloser(strings.NewReader(`{"const":{"tenant":"` + s.TenantID + `"}}`)), nil
	})
	for _, tenant := range []string{"a", "b"} {
		tc := pi.ToolContext{Scope: pi.Scope{TenantID: tenant}, Definition: tool, Call: pi.ToolCall{Arguments: json.RawMessage(`{"tenant":"` + tenant + `"}`)}}
		if e := v.Validate(context.Background(), tc); e != nil {
			t.Fatal(e)
		}
	}
}

type model struct{ calls int }

func (m *model) Generate(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
	m.calls++
	if m.calls == 1 {
		return pi.Message{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "call", Name: "f", Arguments: json.RawMessage(`{"amount":"wrong"}`)}}}, nil
	}
	if !r.Messages[len(r.Messages)-1].IsError {
		return pi.Message{}, errors.New("validation feedback missing")
	}
	return pi.Message{Role: pi.RoleAssistant, Content: "corrected"}, nil
}

type executor struct{ calls int }

func (e *executor) Execute(context.Context, pi.ToolContext) (pi.ToolResult, error) {
	e.calls++
	return pi.ToolResult{}, nil
}
func TestRuntimeKnownValidationFeedback(t *testing.T) {
	m := &model{}
	e := &executor{}
	r, err := pi.New(pi.Config{Store: memory.New(), Model: m, Executor: e, Validator: schema.New(nil)})
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.Run(context.Background(), pi.Request{ID: "schema", Messages: []pi.Message{{Role: pi.RoleUser, Content: "start"}}, Tools: []pi.Tool{{Name: "f", Parameters: json.RawMessage(`{"type":"object","properties":{"amount":{"type":"number"}},"required":["amount"]}`)}}})
	if err != nil || s.Status != pi.RunCompleted || e.calls != 0 || m.calls != 2 {
		t.Fatalf("status=%s model=%d exec=%d err=%v", s.Status, m.calls, e.calls, err)
	}
}
