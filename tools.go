package pi

import "context"

type ToolExecutionMode string

const (
	ToolExecutionDefault    ToolExecutionMode = ""
	ToolExecutionSequential ToolExecutionMode = "sequential"
	ToolExecutionParallel   ToolExecutionMode = "parallel"
)

// ToolValidator returns an error matching ErrInvalidInput for known argument
// rejection. Infrastructure/schema errors stop the Run, rather than pretending
// that an ambiguous tool call has a known business outcome.
type ToolValidator interface {
	Validate(context.Context, ToolContext) error
}
type ToolSchemaValidator interface {
	ValidateSchema(context.Context, Scope, Tool) error
}

func findTool(s Snapshot, name string) (Tool, bool) {
	for _, t := range s.Tools {
		if t.Name == name {
			return CloneTools([]Tool{t})[0], true
		}
	}
	return Tool{}, false
}
