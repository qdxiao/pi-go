package chatcompletions_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	pi "github.com/qdxiao/pi-go"
	chat "github.com/qdxiao/pi-go/adapters/chatcompletions"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestStreamingCancellationAndSizeLimit(t *testing.T) {
	started := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		frame(w, chunk(map[string]any{"role": "assistant", "content": "prefix"}, nil))
		w.(http.Flusher).Flush()
		close(started)
		<-r.Context().Done()
	}))
	defer s.Close()
	m, _ := chat.NewDeepSeek(chat.Options{BaseURL: s.URL, AllowHTTP: true, APIKey: "key", Model: "fixture", Streaming: true})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, e := m.Generate(ctx, pi.ModelRequest{Messages: []pi.Message{{Role: pi.RoleUser, Content: "hi"}}}, nil)
		result <- e
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		cancel()
		t.Fatal("stream did not start")
	}
	cancel()
	if e := <-result; !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	size := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"larger than configured limit"},"finish_reason":"stop"}]}`)
	}))
	defer size.Close()
	m, _ = chat.NewDeepSeek(chat.Options{BaseURL: size.URL, AllowHTTP: true, APIKey: "key", Model: "fixture", MaxResponseBytes: 20})
	if _, e := m.Generate(context.Background(), pi.ModelRequest{Messages: []pi.Message{{Role: pi.RoleUser, Content: "hi"}}}, nil); !errors.Is(e, chat.ErrResponseSize) {
		t.Fatal(e)
	}
}

func TestInvalidOptionsAndTruncatedNonStream(t *testing.T) {
	for _, o := range []chat.Options{{Provider: "p", Model: "m", APIKey: "k", BaseURL: "http://example.test"}, {Provider: "p", Model: "m", APIKey: "k", BaseURL: "https://example.test?secret=value"}, {Provider: "p", Model: "m", APIKey: "k", BaseURL: "https://example.test", Extra: map[string]json.RawMessage{"messages": json.RawMessage(`[]`)}}} {
		if _, e := chat.New(o); !errors.Is(e, pi.ErrInvalidInput) {
			t.Fatal(e)
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"partial"},"finish_reason":"length"}]}`)
	}))
	defer s.Close()
	m, _ := chat.NewDeepSeek(chat.Options{BaseURL: s.URL, AllowHTTP: true, APIKey: "key", Model: "fixture"})
	if _, e := m.Generate(context.Background(), pi.ModelRequest{Messages: []pi.Message{{Role: pi.RoleUser, Content: "hi"}}}, nil); !errors.Is(e, chat.ErrTruncated) {
		t.Fatal(e)
	}
}

func TestMistralLive(t *testing.T) {
	if os.Getenv("MISTRAL_LIVE") != "1" {
		t.Skip("set MISTRAL_LIVE=1, MISTRAL_API_KEY and MISTRAL_MODEL for live provider test")
	}
	m, e := chat.NewMistral(chat.Options{APIKey: os.Getenv("MISTRAL_API_KEY"), Model: os.Getenv("MISTRAL_MODEL"), Streaming: true, MaxOutputTokens: 100})
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	answer, e := m.Generate(ctx, pi.ModelRequest{Messages: []pi.Message{{Role: pi.RoleUser, Content: "Reply briefly with OK."}}}, nil)
	if e != nil || answer.Role != pi.RoleAssistant || answer.Content == "" {
		t.Fatal(answer, e)
	}
}
