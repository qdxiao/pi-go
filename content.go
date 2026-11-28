package pi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

type ContentType string

const (
	ContentText     ContentType = "text"
	ContentImage    ContentType = "image"
	ContentArtifact ContentType = "artifact"
)

// Blocks supplement legacy Content; adapters must preserve their order and
// explicitly reject unsupported block types rather than silently dropping them.
type ContentBlock struct {
	Type      ContentType
	Text      string
	Reference *Artifact
}

func validateMessages(messages []Message) error {
	ids := map[string]bool{}
	results := map[string]bool{}
	pending := map[string]bool{}
	for _, m := range messages {
		if err := ValidateMessage(m); err != nil {
			return err
		}
		if len(pending) > 0 && m.Role != RoleTool {
			return errors.New("message inserted before outstanding tool results")
		}
		for _, c := range m.ToolCalls {
			if ids[c.ID] {
				return errors.New("duplicate tool call ID in history")
			}
			ids[c.ID] = true
			pending[c.ID] = true
		}
		if m.Role == RoleTool {
			if !ids[m.ToolCallID] || results[m.ToolCallID] {
				return errors.New("orphan or duplicate tool result")
			}
			results[m.ToolCallID] = true
			delete(pending, m.ToolCallID)
		}
	}
	return nil
}
func ValidateMessage(m Message) error {
	if e := validateModelFields(m); e != nil {
		return e
	}
	if m.Version > CurrentMessageVersion {
		return fmt.Errorf("%w: message version %d", ErrUnsupported, m.Version)
	}
	switch m.Role {
	case RoleSystem, RoleUser, RoleAssistant, RoleTool:
	default:
		return errors.New("invalid message role")
	}
	if len(m.Blocks) > 0 && m.Version < 1 {
		return errors.New("content blocks require message version 1")
	}
	for _, b := range m.Blocks {
		switch b.Type {
		case ContentText:
			if b.Reference != nil {
				return errors.New("text block cannot contain attachment")
			}
		case ContentImage, ContentArtifact:
			if b.Reference == nil || b.Reference.URI == "" || b.Text != "" {
				return errors.New("media block requires reference only")
			}
		default:
			return fmt.Errorf("%w: content block %s", ErrUnsupported, b.Type)
		}
	}
	if m.Role != RoleAssistant && len(m.ToolCalls) > 0 {
		return errors.New("only assistant can request tools")
	}
	ids := map[string]bool{}
	for _, c := range m.ToolCalls {
		if e := ValidateJSON(c.Arguments); e != nil {
			return e
		}
		var args map[string]json.RawMessage
		if c.ID == "" || c.Name == "" || ids[c.ID] || json.Unmarshal(c.Arguments, &args) != nil || args == nil {
			return errors.New("invalid tool call ID, name or JSON arguments")
		}
		ids[c.ID] = true
	}
	if m.Role == RoleTool {
		if m.ToolCallID == "" {
			return errors.New("tool result requires call ID")
		}
	} else if m.ToolCallID != "" || m.IsError {
		return errors.New("tool result fields on non-tool message")
	}
	return nil
}
func validateTools(tools []Tool) error {
	seen := map[string]bool{}
	for _, t := range tools {
		if t.Name == "" || seen[t.Name] || !json.Valid(t.Parameters) {
			return errors.New("tools require unique names and valid parameter schemas")
		}
		if e := ValidateJSON(t.Parameters); e != nil {
			return e
		}
		if t.Timeout < 0 || t.MaxResultBytes < 0 {
			return ErrInvalidInput
		}
		if t.ExecutionMode != ToolExecutionDefault && t.ExecutionMode != ToolExecutionSequential && t.ExecutionMode != ToolExecutionParallel {
			return ErrInvalidInput
		}
		if t.Recovery != "" && t.Recovery != Suspend && t.Recovery != Retry && t.Recovery != Resolve {
			return ErrInvalidInput
		}
		seen[t.Name] = true
	}
	return nil
}
func sameCall(a, b ToolCall) bool {
	return a.ID == b.ID && a.Name == b.Name && (bytes.Equal(a.Arguments, b.Arguments) || EqualJSON(a.Arguments, b.Arguments))
}
