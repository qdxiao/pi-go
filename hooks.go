package pi

import "context"

// Hooks receive detached values. They observe or veto, never mutate canonical
// history. A non-nil error stops the invocation; context cancellation is kept.
// AfterTool runs before saving the result, so its failure leaves outcome unknown.
// AfterCommit cannot veto a successful write. Hooks can run again on recovery;
// host side effects must tolerate replay. Callbacks must not panic or retain and
// asynchronously mutate input values. Context building is a later, separate API.
type Hooks struct {
	BeforeModel  func(context.Context, ModelRequest) error
	AfterModel   func(context.Context, ModelRequest, Message) error
	BeforeTool   func(context.Context, ToolContext) error
	AfterTool    func(context.Context, ToolContext, ToolResult) error
	BeforeCommit func(context.Context, Snapshot) error
	AfterCommit  func(context.Context, Snapshot)
}
