// Package pi implements an embeddable agent orchestration runtime.
package pi

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrConflict  = errors.New("revision conflict")
	ErrBusy      = errors.New("run is owned by another executor")
	ErrSuspended = errors.New("tool outcome unknown; recovery required")
	ErrBudget    = errors.New("run budget exhausted")
	ErrTerminal  = errors.New("run already completed")
)

// Scope is supplied by the authenticated host, never by model arguments.
type Scope struct{ TenantID, UserID, ProjectID string }
type Tool struct {
	Name, Description string
	Parameters        json.RawMessage
	Version           string            `json:",omitempty"`
	ExecutionMode     ToolExecutionMode `json:",omitempty"`
	Timeout           time.Duration     `json:",omitempty"`
	MaxResultBytes    int               `json:",omitempty"`
	Recovery          Recovery          `json:",omitempty"`
}
type ToolCall struct {
	ID, Name  string
	Arguments json.RawMessage
}
type Message struct {
	// Version 0 is the legacy text representation; version 1 permits Blocks.
	Version      uint
	Role         Role
	Content      string
	Blocks       []ContentBlock
	ToolCalls    []ToolCall
	ToolCallID   string
	IsError      bool
	Usage        *Usage                     `json:",omitempty"`
	Model        *ModelInfo                 `json:",omitempty"`
	Reasoning    string                     `json:",omitempty"`
	FinishReason string                     `json:",omitempty"`
	ProviderData map[string]json.RawMessage `json:",omitempty"`
}
type ModelRequest struct {
	StepID              string `json:",omitempty"`
	Scope               Scope
	RunID, Instructions string
	Metadata            map[string]string
	Messages            []Message
	Tools               []Tool
}
type Model interface {
	Generate(context.Context, ModelRequest, func(string)) (Message, error)
}
type ToolContext struct {
	Scope    Scope
	RunID    string
	Metadata map[string]string
	// Fence is the current ownership generation, when the store exposes one.
	// A downstream service may enforce it; it is not part of model arguments.
	Fence      uint64
	Definition Tool
	Call       ToolCall
}
type ToolResult struct {
	Content string
	IsError bool
}
type ToolExecutor interface {
	// Execute returns known business failures through ToolResult.IsError.
	// A non-nil error leaves the outcome unknown, requiring recovery on Resume.
	Execute(context.Context, ToolContext) (ToolResult, error)
}
type Policy interface {
	Authorize(context.Context, ToolContext) error
}

type ResourceRef struct{ URI, Version string }
type Resource struct {
	Ref           ResourceRef
	Content, Hash string
}
type ResourceResolver interface {
	Resolve(context.Context, Scope, ResourceRef) (Resource, error)
}
type Memory struct {
	ID, Content, Source, Version string
	ExpiresAt                    time.Time
}
type MemoryStore interface {
	Search(context.Context, Scope, string, int) ([]Memory, error)
	Put(context.Context, Scope, Memory) (Memory, error)
	Delete(context.Context, Scope, string, string) error
}
type Artifact struct {
	URI, Version, ContentType, Hash string
	Size                            int64 `json:",omitempty"`
	ExpiresAt                       int64 `json:",omitempty"`
}
type ArtifactStore interface {
	Put(context.Context, Scope, []byte, string) (Artifact, error)
	Get(context.Context, Scope, Artifact) ([]byte, error)
	Delete(context.Context, Scope, Artifact) error
}

type CallState struct {
	Call     ToolCall
	Status   ToolStatus
	Result   *ToolResult
	Rejected bool
}
type Snapshot struct {
	Loop                                   *LoopCheckpoint `json:",omitempty"`
	Version                                uint
	Scope                                  Scope
	ID, ParentRunID                        string
	SessionID, BranchID, BaseHead, InputID string
	Revision                               uint64
	Status                                 RunStatus
	StopReason                             string
	SteeredIDs                             []string
	Prepared                               *PreparedContext
	ContextHistory                         []PreparedContext
	Metadata                               map[string]string
	Instructions                           string
	ResourceRefs                           []ResourceRef
	Resources                              []Resource
	ResourcesReady                         bool
	Manifest                               *ResourceManifest  `json:",omitempty"`
	SelectedSkills                         []string           `json:",omitempty"`
	ResourceVariables                      map[string]string  `json:",omitempty"`
	Journal                                []DurableEvent     `json:",omitempty"`
	Approvals                              []ApprovalRequest  `json:",omitempty"`
	Decisions                              []ApprovalDecision `json:",omitempty"`
	StartedAt                              time.Time
	Budget                                 BudgetLimits
	ToolAttempts                           int
	LastDispatchCallID                     string
	Forecasts                              []BudgetForecast `json:",omitempty"`
	Costs                                  []CostRecord     `json:",omitempty"`
	Messages                               []Message
	Tools                                  []Tool
	Calls                                  []CallState
	Turns, MaxTurns                        int
}

// StateStore must isolate all keys by Scope and atomically persist each snapshot.
// Acquire returns a non-expiring exclusive lease. Save must check both the lease
// and expected revision and increment revision once. Load returns detached data.
// Production implementations must define safe recovery of abandoned leases.
type StateStore interface {
	Create(context.Context, Snapshot) error
	Load(context.Context, Scope, string) (Snapshot, error)
	Acquire(context.Context, Scope, string) (string, error)
	Save(context.Context, Snapshot, uint64, string) error
	Release(context.Context, Scope, string, string) error
}

type Event struct {
	Type                 EventType
	RunID, CallID, Delta string
	Status               RunStatus
	Scope                Scope
	ModelDelta           *ModelDelta
}

// EventSink runs synchronously. It must not panic or block indefinitely. Deltas
// are provisional; consumers should use saved snapshots as authoritative state.
type EventSink func(Event)
type Recovery string

const (
	Suspend Recovery = "suspend"
	Retry   Recovery = "retry"
	Resolve Recovery = "resolve"
)

type RecoveryResolver interface {
	Resolve(context.Context, ToolContext) (ToolResult, error)
}
type Config struct {
	Loop                                  Loop
	Steps                                 []StepBinding
	Model                                 Model
	Store                                 StateStore
	Executor                              ToolExecutor
	Policy                                Policy
	Resources                             ResourceResolver
	Events                                EventSink
	Recovery                              Recovery
	Resolver                              RecoveryResolver
	Hooks                                 Hooks
	RecoveryDecider                       RecoveryDecider
	ContextBuilder                        ContextBuilder
	Memory                                *MemoryConfig
	AutoCompact                           *AutoCompactionConfig
	Validator                             ToolValidator
	MaxParallelTools                      int
	MaxResourceBytes, MaxInstructionBytes int
	DurableEvents                         DurableEventSink
	BudgetEstimator                       BudgetEstimator
	CostEstimator                         CostEstimator
	BudgetPolicy                          BudgetPolicy
}
type Request struct {
	LoopState                     json.RawMessage `json:",omitempty"`
	MaxSteps                      int             `json:",omitempty"`
	Scope                         Scope
	SessionID, BranchID, InputID  string
	ID, ParentRunID, Instructions string
	Messages                      []Message
	Tools                         []Tool
	Resources                     []ResourceRef
	MaxTurns                      int
	// Metadata is safe host routing/correlation data, persisted in the snapshot.
	// Do not put credentials or secret values here.
	Metadata          map[string]string
	Manifest          *ResourceManifest
	SelectedSkills    []string
	ResourceVariables map[string]string
	Budget            BudgetLimits
}
