// Package deepseek is a verification-only pi.Model adapter using Chat Completions.
package deepseek

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	pi "github.com/qdxiao/pi-go"
)

type Model struct {
	endpoint, key, name string
	client              *http.Client
}

func New(baseURL, key, name string, client *http.Client) (*Model, error) {
	if baseURL == "" {
		baseURL = "https://api.deepseek.com"
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid base URL")
	}
	if key == "" || name == "" {
		return nil, errors.New("API key and model name required")
	}
	if client == nil {
		client = &http.Client{Timeout: 90 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	return &Model{endpoint: strings.TrimRight(baseURL, "/") + "/chat/completions", key: key, name: name, client: client}, nil
}

type function struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Arguments   string          `json:"arguments,omitempty"`
}
type toolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}
type wireMessage struct {
	Role    string     `json:"role"`
	Content string     `json:"content"`
	Calls   []toolCall `json:"tool_calls,omitempty"`
	CallID  string     `json:"tool_call_id,omitempty"`
}
type wireTool struct {
	Type     string   `json:"type"`
	Function function `json:"function"`
}

func (m *Model) Generate(ctx context.Context, r pi.ModelRequest, emit func(string)) (pi.Message, error) {
	messages := []wireMessage{{Role: "system", Content: r.Instructions}}
	for _, msg := range r.Messages {
		if len(msg.Blocks) > 0 {
			return pi.Message{}, fmt.Errorf("%w: DeepSeek verification adapter does not support content blocks", pi.ErrUnsupported)
		}
		w := wireMessage{Role: string(msg.Role), Content: msg.Content, CallID: msg.ToolCallID}
		for _, c := range msg.ToolCalls {
			w.Calls = append(w.Calls, toolCall{ID: c.ID, Type: "function", Function: function{Name: c.Name, Arguments: string(c.Arguments)}})
		}
		messages = append(messages, w)
	}
	var tools []wireTool
	for _, t := range r.Tools {
		tools = append(tools, wireTool{Type: "function", Function: function{Name: t.Name, Description: t.Description, Parameters: t.Parameters}})
	}
	body, err := json.Marshal(struct {
		Model     string            `json:"model"`
		Messages  []wireMessage     `json:"messages"`
		Tools     []wireTool        `json:"tools,omitempty"`
		Stream    bool              `json:"stream"`
		MaxTokens int               `json:"max_tokens"`
		Thinking  map[string]string `json:"thinking"`
	}{m.name, messages, tools, false, 4096, map[string]string{"type": "disabled"}})
	if err != nil {
		return pi.Message{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(body))
	if err != nil {
		return pi.Message{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.key)
	resp, err := m.client.Do(req)
	if err != nil {
		return pi.Message{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return pi.Message{}, fmt.Errorf("DeepSeek HTTP %d (response body omitted)", resp.StatusCode)
	}
	const limit = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return pi.Message{}, err
	}
	if len(data) > limit {
		return pi.Message{}, errors.New("DeepSeek response too large")
	}
	var result struct {
		Choices []struct {
			Message      wireMessage `json:"message"`
			FinishReason string      `json:"finish_reason"`
		} `json:"choices"`
	}
	if err = json.Unmarshal(data, &result); err != nil {
		return pi.Message{}, fmt.Errorf("invalid DeepSeek JSON: %w", err)
	}
	if len(result.Choices) != 1 {
		return pi.Message{}, errors.New("expected one DeepSeek choice")
	}
	choice := result.Choices[0]
	if choice.FinishReason != "stop" && choice.FinishReason != "tool_calls" {
		return pi.Message{}, fmt.Errorf("incomplete DeepSeek response: %s", choice.FinishReason)
	}
	out := pi.Message{Role: pi.Role(choice.Message.Role), Content: choice.Message.Content}
	for _, c := range choice.Message.Calls {
		if c.Type != "function" {
			return pi.Message{}, errors.New("unsupported tool call type")
		}
		out.ToolCalls = append(out.ToolCalls, pi.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: json.RawMessage(c.Function.Arguments)})
	}
	if emit != nil && out.Content != "" {
		emit(out.Content)
	}
	return out, nil
}

var _ pi.Model = (*Model)(nil)
