package pi

import (
	"context"
	"errors"
	"fmt"
)

var (
	ErrInvalidInput = errors.New("invalid input")
	ErrPermission   = errors.New("permission denied")
	ErrModel        = errors.New("model error")
	ErrTool         = errors.New("tool error")
	ErrStorage      = errors.New("storage error")
	ErrResource     = errors.New("resource error")
	ErrHook         = errors.New("hook error")
	ErrInvalidState = errors.New("invalid state")
	ErrStep         = errors.New("custom step error")
	ErrLoop         = errors.New("loop error")
	ErrUnsupported  = errors.New("unsupported version or capability")
)

type ErrorKind string

const (
	KindLoop        ErrorKind = "loop"
	KindStep        ErrorKind = "step"
	KindInput       ErrorKind = "input"
	KindPermission  ErrorKind = "permission"
	KindConcurrency ErrorKind = "concurrency"
	KindModel       ErrorKind = "model"
	KindTool        ErrorKind = "tool"
	KindStorage     ErrorKind = "storage"
	KindResource    ErrorKind = "resource"
	KindHook        ErrorKind = "hook"
	KindState       ErrorKind = "state"
	KindBudget      ErrorKind = "budget"
	KindCanceled    ErrorKind = "canceled"
)

// RuntimeError preserves the original cause for errors.Is/As. Kind identifies
// the boundary, except context cancellation always has KindCanceled.
type RuntimeError struct {
	Kind              ErrorKind
	Op, RunID, CallID string
	Cause             error
	category          error
}

func (e *RuntimeError) Error() string        { return fmt.Sprintf("pi %s: %v", e.Op, e.Cause) }
func (e *RuntimeError) Unwrap() error        { return e.Cause }
func (e *RuntimeError) Is(target error) bool { return target == e.category }
func wrap(kind ErrorKind, op, id, call string, err error) error {
	if err == nil {
		return nil
	}
	category := map[ErrorKind]error{KindLoop: ErrLoop, KindStep: ErrStep, KindInput: ErrInvalidInput, KindPermission: ErrPermission, KindModel: ErrModel, KindTool: ErrTool, KindStorage: ErrStorage, KindResource: ErrResource, KindHook: ErrHook, KindState: ErrInvalidState, KindBudget: ErrBudget}[kind]
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		kind = KindCanceled
	} else if kind == KindStorage && (errors.Is(err, ErrBusy) || errors.Is(err, ErrConflict)) {
		kind = KindConcurrency
	}
	return &RuntimeError{Kind: kind, Op: op, RunID: id, CallID: call, Cause: err, category: category}
}
