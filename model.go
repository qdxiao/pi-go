package pi

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
)

type ModelCapabilities struct {
	Tools, Streaming, Images, Files, Reasoning, Usage bool
	MaxContextTokens, MaxOutputTokens                 int
}
type ModelInfo struct {
	Provider, ModelID, Revision string
	Capabilities                ModelCapabilities
}
type ModelDescriber interface{ Info() ModelInfo }
type Usage struct{ InputTokens, OutputTokens, CachedInputTokens, CacheWriteTokens, ReasoningTokens int64 }

func (u Usage) Total() int64 { return saturatedAdd(u.InputTokens, u.OutputTokens) }
func (u Usage) Valid() bool {
	return u.InputTokens >= 0 && u.OutputTokens >= 0 && u.InputTokens <= math.MaxInt64-u.OutputTokens && u.CachedInputTokens >= 0 && u.CacheWriteTokens >= 0 && u.ReasoningTokens >= 0 && u.CachedInputTokens <= u.InputTokens && u.ReasoningTokens <= u.OutputTokens
}

type ModelDeltaKind string

const (
	DeltaText      ModelDeltaKind = "text"
	DeltaTool      ModelDeltaKind = "tool"
	DeltaReasoning ModelDeltaKind = "reasoning"
	DeltaUsage     ModelDeltaKind = "usage"
)

type ModelDelta struct {
	Kind               ModelDeltaKind
	Text, CallID, Name string
	Index              int
	Usage              *Usage
}

func (d ModelDelta) Clone() ModelDelta {
	if d.Usage != nil {
		u := *d.Usage
		d.Usage = &u
	}
	return d
}

type DetailedModel interface {
	GenerateDetailed(context.Context, ModelRequest, func(ModelDelta)) (Message, error)
}

// KnownUsage counts committed local assistant responses. Missing usage is counted
// separately and never silently interpreted as free provider usage.
func (s Snapshot) KnownUsage() (Usage, int) {
	var total Usage
	unknown := 0
	imported := 0
	for _, m := range s.Messages {
		if m.Role == RoleAssistant {
			imported++
		}
	}
	imported = max(0, imported-s.Turns)
	for _, m := range s.Messages {
		if m.Role != RoleAssistant {
			continue
		}
		if imported > 0 {
			imported--
			continue
		}
		if m.Usage == nil {
			unknown++
			continue
		}
		u := m.Usage
		total.InputTokens = saturatedAdd(total.InputTokens, u.InputTokens)
		total.OutputTokens = saturatedAdd(total.OutputTokens, u.OutputTokens)
		total.CachedInputTokens = saturatedAdd(total.CachedInputTokens, u.CachedInputTokens)
		total.CacheWriteTokens = saturatedAdd(total.CacheWriteTokens, u.CacheWriteTokens)
		total.ReasoningTokens = saturatedAdd(total.ReasoningTokens, u.ReasoningTokens)
	}
	return total, unknown
}
func validateModelFields(m Message) error {
	if m.Usage != nil || m.Model != nil || m.Reasoning != "" || m.FinishReason != "" || len(m.ProviderData) > 0 {
		if m.Version < 2 {
			return fmt.Errorf("%w: model metadata requires message version 2", ErrInvalidInput)
		}
		if m.Role != RoleAssistant {
			return ErrInvalidInput
		}
	}
	if m.Usage != nil && !m.Usage.Valid() {
		return ErrInvalidInput
	}
	if m.Model != nil && (m.Model.Provider == "" || m.Model.ModelID == "") {
		return ErrInvalidInput
	}
	for _, raw := range m.ProviderData {
		if !json.Valid(raw) {
			return ErrInvalidInput
		}
	}
	return nil
}
