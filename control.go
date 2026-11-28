package pi

import (
	"context"
	"errors"
	"time"
)

// Terminate is durable termination, separate from invocation cancellation. It
// never steals ownership: stop the worker first, then terminate the stored Run.
func (r *Runtime) Terminate(ctx context.Context, scope Scope, id string, status RunStatus, reason string) (out Snapshot, err error) {
	if status != RunCanceled && status != RunFailed {
		return out, wrap(KindInput, "terminate", id, "", ErrInvalidInput)
	}
	lease, e := r.cfg.Store.Acquire(ctx, scope, id)
	if e != nil {
		return out, wrap(KindStorage, "acquire", id, "", e)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		err = errors.Join(err, wrap(KindStorage, "release", id, "", r.cfg.Store.Release(cleanup, scope, id, lease)))
	}()
	loaded, e := r.cfg.Store.Load(ctx, scope, id)
	if e != nil {
		return out, wrap(KindStorage, "load", id, "", e)
	}
	if loaded.Scope != scope || loaded.ID != id {
		return out, wrap(KindState, "terminate", id, "", ErrInvalidState)
	}
	before, e := UpgradeSnapshot(loaded)
	if e != nil {
		return out, wrap(KindState, "terminate", id, "", e)
	}
	out = before.Clone()
	if before.Status.Terminal() {
		return out, wrap(KindState, "terminate", id, "", ErrTerminal)
	}
	next := before.Clone()
	next.Status = status
	next.StopReason = reason
	next = appendJournal(&before, next)
	if e = ValidateTransition(before, next); e != nil {
		return out, wrap(KindState, "terminate", id, "", e)
	}
	if h := r.cfg.Hooks.BeforeCommit; h != nil {
		if e = h(ctx, next.Clone()); e != nil {
			return out, wrap(KindHook, "before_commit", id, "", e)
		}
	}
	if e = r.cfg.Store.Save(ctx, next.Clone(), before.Revision, lease); e != nil {
		return out, wrap(KindStorage, "terminate", id, "", e)
	}
	next.Revision++
	out = next.Clone()
	if h := r.cfg.Hooks.AfterCommit; h != nil {
		h(ctx, next.Clone())
	}
	if r.cfg.Events != nil {
		r.cfg.Events(Event{Type: EventCheckpoint, Scope: scope, RunID: id, Status: status})
	}
	return out, r.deliverEvents(ctx, next, len(before.Journal))
}
