package pi

import "context"

type ModelFunc func(context.Context, ModelRequest, func(string)) (Message, error)

func (f ModelFunc) Generate(ctx context.Context, r ModelRequest, emit func(string)) (Message, error) {
	return f(ctx, r, emit)
}

type ToolExecutorFunc func(context.Context, ToolContext) (ToolResult, error)

func (f ToolExecutorFunc) Execute(ctx context.Context, t ToolContext) (ToolResult, error) {
	return f(ctx, t)
}

type PolicyFunc func(context.Context, ToolContext) error

func (f PolicyFunc) Authorize(ctx context.Context, t ToolContext) error { return f(ctx, t) }

type ResourceResolverFunc func(context.Context, Scope, ResourceRef) (Resource, error)

func (f ResourceResolverFunc) Resolve(ctx context.Context, s Scope, r ResourceRef) (Resource, error) {
	return f(ctx, s, r)
}

type DurableEventSinkFunc func(context.Context, DurableEvent) error

func (f DurableEventSinkFunc) Deliver(ctx context.Context, event DurableEvent) error {
	return f(ctx, event)
}
