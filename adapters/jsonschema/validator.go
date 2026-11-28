// Package jsonschema provides optional Draft 2020-12 tool validation. External
// schema fetching is disabled unless a host explicitly injects a scoped loader.
package jsonschema

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	pi "github.com/qdxiao/pi-go"
	js "github.com/santhosh-tekuri/jsonschema/v5"
)

type Loader func(context.Context, pi.Scope, string) (io.ReadCloser, error)
type Validator struct {
	mu     sync.Mutex
	cache  map[string]*js.Schema
	loader Loader
}

func New(loader Loader) *Validator { return &Validator{cache: map[string]*js.Schema{}, loader: loader} }
func (v *Validator) compile(ctx context.Context, scope pi.Scope, tool pi.Tool) (*js.Schema, error) {
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	if e := pi.ValidateJSON(tool.Parameters); e != nil {
		return nil, errors.Join(pi.ErrInvalidState, e)
	}
	key := pi.StorageKey(scope, pi.StorageKey(pi.Scope{ProjectID: tool.Version}, string(tool.Parameters)))
	v.mu.Lock()
	defer v.mu.Unlock()
	if found := v.cache[key]; found != nil {
		return found, nil
	}
	compiler := js.NewCompiler()
	compiler.Draft = js.Draft2020
	compiler.LoadURL = func(uri string) (io.ReadCloser, error) {
		if v.loader == nil {
			return nil, fmt.Errorf("%w: external schema loading disabled", pi.ErrUnsupported)
		}
		return v.loader(ctx, scope, uri)
	}
	uri := "https://pi-go.invalid/schemas/" + key + ".json"
	if e := compiler.AddResource(uri, bytes.NewReader(tool.Parameters)); e != nil {
		return nil, errors.Join(pi.ErrInvalidState, e)
	}
	schema, e := compiler.Compile(uri)
	if e != nil {
		return nil, errors.Join(pi.ErrInvalidState, e)
	}
	if e = ctx.Err(); e != nil {
		return nil, e
	}
	v.cache[key] = schema
	return schema, nil
}
func (v *Validator) ValidateSchema(ctx context.Context, scope pi.Scope, tool pi.Tool) error {
	_, e := v.compile(ctx, scope, tool)
	return e
}
func (v *Validator) Validate(ctx context.Context, tool pi.ToolContext) error {
	schema, e := v.compile(ctx, tool.Scope, tool.Definition)
	if e != nil {
		return e
	}
	if e = pi.ValidateJSON(tool.Call.Arguments); e != nil {
		return e
	}
	decoder := json.NewDecoder(bytes.NewReader(tool.Call.Arguments))
	decoder.UseNumber()
	var value any
	if e = decoder.Decode(&value); e != nil {
		return errors.Join(pi.ErrInvalidInput, e)
	}
	if e = schema.Validate(value); e != nil {
		return fmt.Errorf("%w: %v", pi.ErrInvalidInput, e)
	}
	return ctx.Err()
}

var _ pi.ToolValidator = (*Validator)(nil)
var _ pi.ToolSchemaValidator = (*Validator)(nil)
