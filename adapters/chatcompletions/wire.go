package chatcompletions

import (
	"context"
	"encoding/json"
	"fmt"
	pi "github.com/qdxiao/pi-go"
	"strings"
)

type function struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Arguments   string          `json:"arguments,omitempty"`
}
type call struct {
	Index    int      `json:"index,omitempty"`
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function function `json:"function"`
}
type message struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
	Reasoning string          `json:"reasoning_content,omitempty"`
	Calls     []call          `json:"tool_calls,omitempty"`
	CallID    string          `json:"tool_call_id,omitempty"`
}
type tool struct {
	Type     string   `json:"type"`
	Function function `json:"function"`
}
type usage struct {
	Input        *int64 `json:"prompt_tokens"`
	Output       *int64 `json:"completion_tokens"`
	Total        int64  `json:"total_tokens"`
	CacheHit     int64  `json:"prompt_cache_hit_tokens"`
	InputDetails struct {
		Cached int64 `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
	OutputDetails struct {
		Reasoning int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u usage) core() (pi.Usage, error) {
	if u.Input == nil || u.Output == nil {
		return pi.Usage{}, pi.ErrInvalidState
	}
	cached := u.CacheHit
	if u.InputDetails.Cached > cached {
		cached = u.InputDetails.Cached
	}
	core := pi.Usage{InputTokens: *u.Input, OutputTokens: *u.Output, CachedInputTokens: cached, ReasoningTokens: u.OutputDetails.Reasoning}
	if !core.Valid() || (u.Total != 0 && u.Total != core.Total()) {
		return pi.Usage{}, pi.ErrInvalidState
	}
	return core, nil
}

type response struct {
	ID, Model string
	Choices   []struct {
		Index        int     `json:"index"`
		Message      message `json:"message"`
		Delta        message `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	} `json:"choices"`
	Usage *usage `json:"usage"`
}

func (m *Model) encodeMessage(ctx context.Context, scope pi.Scope, input pi.Message) (message, error) {
	if e := pi.ValidateMessage(input); e != nil {
		return message{}, e
	}
	w := message{Role: string(input.Role), Reasoning: input.Reasoning, CallID: input.ToolCallID}
	if input.Reasoning != "" && !m.opts.Capabilities.Reasoning {
		return w, pi.ErrUnsupported
	}
	content := any(input.Content)
	if len(input.Blocks) > 0 {
		var parts []map[string]any
		if input.Content != "" {
			parts = append(parts, map[string]any{"type": "text", "text": input.Content})
		}
		for _, b := range input.Blocks {
			if b.Type == pi.ContentText {
				parts = append(parts, map[string]any{"type": "text", "text": b.Text})
				continue
			}
			if b.Type == pi.ContentImage && !m.opts.Capabilities.Images || b.Type == pi.ContentArtifact && !m.opts.Capabilities.Files {
				return w, pi.ErrUnsupported
			}
			if m.opts.Media == nil {
				return w, fmt.Errorf("%w: media resolver required", pi.ErrUnsupported)
			}
			media, e := m.opts.Media.Resolve(ctx, scope, *b.Reference)
			if e != nil {
				return w, e
			}
			if b.Type == pi.ContentImage {
				if !(strings.HasPrefix(media.URL, "https://") || strings.HasPrefix(media.URL, "http://") || strings.HasPrefix(media.URL, "data:image/")) {
					return w, pi.ErrInvalidInput
				}
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": media.URL}})
			} else {
				if (media.FileID == "") == (media.FileData == "") {
					return w, pi.ErrInvalidInput
				}
				part := map[string]any{"type": "file"}
				if media.FileID != "" {
					part["file_id"] = media.FileID
				} else {
					part["file_data"] = media.FileData
				}
				if media.Filename != "" {
					part["filename"] = media.Filename
				}
				parts = append(parts, part)
			}
		}
		content = parts
	}
	var e error
	w.Content, e = json.Marshal(content)
	if e != nil {
		return w, e
	}
	for _, c := range input.ToolCalls {
		w.Calls = append(w.Calls, call{ID: c.ID, Type: "function", Function: function{Name: c.Name, Arguments: string(c.Arguments)}})
	}
	return w, nil
}
func (m *Model) body(ctx context.Context, r pi.ModelRequest) ([]byte, error) {
	if len(r.Tools) > 0 && !m.opts.Capabilities.Tools {
		return nil, pi.ErrUnsupported
	}
	messages := []message{}
	if r.Instructions != "" {
		raw, _ := json.Marshal(r.Instructions)
		messages = append(messages, message{Role: "system", Content: raw})
	}
	for _, item := range r.Messages {
		w, e := m.encodeMessage(ctx, r.Scope, item)
		if e != nil {
			return nil, e
		}
		messages = append(messages, w)
	}
	if len(messages) == 0 {
		return nil, pi.ErrInvalidInput
	}
	tools := []tool{}
	for _, t := range r.Tools {
		tools = append(tools, tool{Type: "function", Function: function{Name: t.Name, Description: t.Description, Parameters: t.Parameters}})
	}
	body := map[string]any{"model": m.opts.Model, "messages": messages, "stream": m.opts.Streaming, "max_tokens": m.opts.MaxOutputTokens}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if m.opts.Streaming && m.opts.IncludeUsage {
		body["stream_options"] = map[string]bool{"include_usage": true}
	}
	for k, v := range m.opts.Extra {
		body[k] = v
	}
	data, e := json.Marshal(body)
	if e != nil {
		return nil, e
	}
	if len(data) > m.opts.MaxRequestBytes {
		return nil, pi.ErrBudget
	}
	return data, nil
}
func (m *Model) decodeResponse(r response) (pi.Message, error) {
	if len(r.Choices) != 1 {
		return pi.Message{}, pi.ErrInvalidState
	}
	choice := r.Choices[0]
	if choice.FinishReason == nil || (*choice.FinishReason != "stop" && *choice.FinishReason != "tool_calls") {
		return pi.Message{}, ErrTruncated
	}
	w := choice.Message
	if w.Reasoning != "" && !m.opts.Capabilities.Reasoning {
		return pi.Message{}, pi.ErrUnsupported
	}
	out := pi.Message{Version: pi.CurrentMessageVersion, Role: pi.Role(w.Role), Reasoning: w.Reasoning, FinishReason: *choice.FinishReason}
	if len(w.Content) > 0 && string(w.Content) != "null" {
		if e := json.Unmarshal(w.Content, &out.Content); e != nil {
			var parts []struct{ Type, Text string }
			if e := json.Unmarshal(w.Content, &parts); e != nil {
				return out, e
			}
			for _, p := range parts {
				if p.Type != "text" {
					return out, pi.ErrUnsupported
				}
				out.Content += p.Text
			}
		}
	}
	for _, c := range w.Calls {
		if c.Type != "function" {
			return out, pi.ErrUnsupported
		}
		out.ToolCalls = append(out.ToolCalls, pi.ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: json.RawMessage(c.Function.Arguments)})
	}
	if *choice.FinishReason == "tool_calls" && len(out.ToolCalls) == 0 || *choice.FinishReason == "stop" && len(out.ToolCalls) > 0 {
		return out, pi.ErrInvalidState
	}
	info := m.Info()
	if r.Model != "" {
		info.ModelID = r.Model
	}
	out.Model = &info
	if r.Usage != nil {
		u, e := r.Usage.core()
		if e != nil {
			return out, e
		}
		out.Usage = &u
	}
	if r.ID != "" {
		id, _ := json.Marshal(r.ID)
		out.ProviderData = map[string]json.RawMessage{"response_id": id}
	}
	if e := pi.ValidateMessage(out); e != nil {
		return out, e
	}
	return out, nil
}
