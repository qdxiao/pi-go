package pi

import (
	"context"
	"fmt"
	"sort"
)

// ToolBinding registers an explicitly supplied host executor. The SDK has no
// built-in shell, file, code execution or subprocess tool implementations.
type ToolBinding struct {
	Definition Tool
	Executor   ToolExecutor
}
type ToolRegistry struct{ bindings map[string]ToolBinding }

func NewToolRegistry(bindings []ToolBinding) (*ToolRegistry, error) {
	r := &ToolRegistry{bindings: map[string]ToolBinding{}}
	for _, binding := range bindings {
		if nilInterface(binding.Executor) || binding.Definition.Version == "" {
			return nil, fmt.Errorf("%w: executor and pinned version required", ErrInvalidInput)
		}
		if e := validateTools([]Tool{binding.Definition}); e != nil {
			return nil, e
		}
		name := binding.Definition.Name
		if _, exists := r.bindings[name]; exists {
			return nil, fmt.Errorf("%w: duplicate tool", ErrInvalidInput)
		}
		binding.Definition = CloneTools([]Tool{binding.Definition})[0]
		r.bindings[name] = binding
	}
	return r, nil
}
func (r *ToolRegistry) Tools() []Tool {
	var names []string
	for name := range r.bindings {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []Tool
	for _, name := range names {
		out = append(out, r.bindings[name].Definition)
	}
	return CloneTools(out)
}
func (r *ToolRegistry) Execute(ctx context.Context, tool ToolContext) (ToolResult, error) {
	binding, ok := r.bindings[tool.Call.Name]
	if !ok || tool.Definition.Name != tool.Call.Name || tool.Definition.Version != binding.Definition.Version || !EqualJSON(tool.Definition.Parameters, binding.Definition.Parameters) {
		return ToolResult{IsError: true, Content: "registered tool declaration does not match pinned Run version"}, nil
	}
	return binding.Executor.Execute(ctx, tool.Clone())
}
