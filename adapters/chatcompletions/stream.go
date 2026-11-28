package chatcompletions

import (
	"bufio"
	"encoding/json"
	"errors"
	pi "github.com/qdxiao/pi-go"
	"io"
	"sort"
	"strings"
)

// stream assembles function arguments by index. No partial tool request is
// executable: only a complete validated Message is returned to the Runtime.
func (m *Model) stream(body io.Reader, emit func(pi.ModelDelta)) (pi.Message, error) {
	limited := &io.LimitedReader{R: body, N: int64(m.opts.MaxResponseBytes) + 1}
	scanner := bufio.NewScanner(limited)
	scanner.Buffer(make([]byte, 64<<10), m.opts.MaxResponseBytes+1)
	var data []string
	done := false
	finished := false
	var finish string
	var id, modelName string
	var usageResult *usage
	var text, reasoning strings.Builder
	calls := map[int]call{}
	process := func(raw string) error {
		if raw == "[DONE]" {
			done = true
			return nil
		}
		var chunk response
		if e := json.Unmarshal([]byte(raw), &chunk); e != nil {
			return e
		}
		if chunk.ID != "" {
			id = chunk.ID
		}
		if chunk.Model != "" {
			modelName = chunk.Model
		}
		if chunk.Usage != nil {
			u, e := chunk.Usage.core()
			if e != nil {
				return e
			}
			usageResult = chunk.Usage
			emit(pi.ModelDelta{Kind: pi.DeltaUsage, Usage: &u})
		}
		if len(chunk.Choices) == 0 {
			return nil
		}
		if len(chunk.Choices) != 1 || chunk.Choices[0].Index != 0 {
			return pi.ErrInvalidState
		}
		choice := chunk.Choices[0]
		delta := choice.Delta
		if delta.Role != "" && delta.Role != "assistant" {
			return pi.ErrInvalidState
		}
		if finished && (len(delta.Content) > 0 || len(delta.Calls) > 0 || delta.Reasoning != "") {
			return pi.ErrInvalidState
		}
		if len(delta.Content) > 0 && string(delta.Content) != "null" {
			var piece string
			if e := json.Unmarshal(delta.Content, &piece); e != nil {
				return pi.ErrUnsupported
			}
			text.WriteString(piece)
			if piece != "" {
				emit(pi.ModelDelta{Kind: pi.DeltaText, Text: piece})
			}
		}
		if delta.Reasoning != "" {
			if !m.opts.Capabilities.Reasoning {
				return pi.ErrUnsupported
			}
			reasoning.WriteString(delta.Reasoning)
			emit(pi.ModelDelta{Kind: pi.DeltaReasoning, Text: delta.Reasoning})
		}
		for _, part := range delta.Calls {
			if part.Index < 0 || part.Index > 1023 {
				return pi.ErrInvalidState
			}
			current := calls[part.Index]
			current.Index = part.Index
			if part.Type != "" {
				if part.Type != "function" {
					return pi.ErrUnsupported
				}
				current.Type = part.Type
			}
			if part.ID != "" {
				if current.ID == "" {
					current.ID = part.ID
				} else if current.ID != part.ID {
					current.ID += part.ID
				}
			}
			current.Function.Name += part.Function.Name
			current.Function.Arguments += part.Function.Arguments
			calls[part.Index] = current
			emit(pi.ModelDelta{Kind: pi.DeltaTool, Index: part.Index, CallID: current.ID, Name: part.Function.Name, Text: part.Function.Arguments})
		}
		if choice.FinishReason != nil {
			if finished {
				return pi.ErrInvalidState
			}
			finish = *choice.FinishReason
			finished = true
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if len(data) > 0 {
				if e := process(strings.Join(data, "\n")); e != nil {
					return pi.Message{}, e
				}
				data = nil
				if done {
					break
				}
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			value := strings.TrimPrefix(line, "data:")
			value = strings.TrimPrefix(value, " ")
			data = append(data, value)
		}
	}
	if limited.N <= 0 {
		return pi.Message{}, ErrResponseSize
	}
	if e := scanner.Err(); e != nil {
		return pi.Message{}, e
	}
	if !done || !finished {
		return pi.Message{}, errors.Join(ErrTruncated, io.ErrUnexpectedEOF)
	}
	var assembled []call
	indices := []int{}
	for index := range calls {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	for i, index := range indices {
		if index != i {
			return pi.Message{}, pi.ErrInvalidState
		}
		item := calls[index]
		if item.Type == "" {
			return pi.Message{}, pi.ErrInvalidState
		}
		assembled = append(assembled, item)
	}
	content, _ := json.Marshal(text.String())
	wire := response{ID: id, Model: modelName, Usage: usageResult}
	wire.Choices = append(wire.Choices, struct {
		Index        int     `json:"index"`
		Message      message `json:"message"`
		Delta        message `json:"delta"`
		FinishReason *string `json:"finish_reason"`
	}{Message: message{Role: "assistant", Content: content, Reasoning: reasoning.String(), Calls: assembled}, FinishReason: &finish})
	return m.decodeResponse(wire)
}
