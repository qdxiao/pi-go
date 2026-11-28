// Package entrypoints demonstrates host-owned HTTP, queue and task entrypoints.
// Importing it starts no server, worker, scheduler or background goroutine.
package entrypoints

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	pi "github.com/qdxiao/pi-go"
)

type Input struct{ RunID, SessionID, Text string }
type Host struct {
	Runtime      *pi.Runtime
	Store        pi.StateStore
	Tools        []pi.Tool
	Instructions string
	// Authenticate returns a trusted Scope; never decode Scope from request JSON.
	Authenticate func(*http.Request) (pi.Scope, error)
}

func (h Host) RunOrResume(ctx context.Context, scope pi.Scope, input Input) (pi.Snapshot, error) {
	if input.RunID == "" || input.Text == "" {
		return pi.Snapshot{}, pi.ErrInvalidInput
	}
	stored, e := h.Store.Load(ctx, scope, input.RunID)
	if e == nil {
		if stored.Scope != scope || stored.ID != input.RunID || stored.SessionID != input.SessionID || len(stored.Messages) == 0 || stored.Messages[0].Content != input.Text {
			return pi.Snapshot{}, pi.ErrConflict
		}
		if stored.Status.Terminal() {
			return stored, nil
		}
		return h.Runtime.Resume(ctx, scope, input.RunID)
	}
	if !errors.Is(e, pi.ErrNotFound) {
		return pi.Snapshot{}, e
	}
	return h.Runtime.Run(ctx, pi.Request{ID: input.RunID, SessionID: input.SessionID, Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: input.Text}}, Tools: pi.CloneTools(h.Tools), Instructions: h.Instructions})
}
func (h Host) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if h.Authenticate == nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	scope, e := h.Authenticate(r)
	if e != nil {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input Input
	if e = decoder.Decode(&input); e != nil {
		http.Error(w, "invalid input", http.StatusBadRequest)
		return
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		http.Error(w, "invalid input", http.StatusBadRequest)
		return
	}
	s, e := h.RunOrResume(r.Context(), scope, input)
	status := http.StatusOK
	code := ""
	if e != nil {
		status = http.StatusBadGateway
		code = "interrupted"
		if errors.Is(e, pi.ErrInvalidInput) {
			status = 400
			code = "input"
		}
		if errors.Is(e, pi.ErrPermission) {
			status = 403
			code = "permission"
		}
		if errors.Is(e, pi.ErrConflict) || errors.Is(e, pi.ErrBusy) {
			status = 409
			code = "conflict"
		}
		if errors.Is(e, pi.ErrBudget) {
			status = 429
			code = "budget"
		}
		if errors.Is(e, pi.ErrApprovalRequired) {
			status = 202
			code = "approval_required"
		}
		if s.Status == pi.RunCompleted {
			status = 200
			code = "post_commit_error"
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(struct {
		RunID  string
		Status pi.RunStatus
		Error  string
	}{s.ID, s.Status, code})
}

// Delivery is supplied by the host's queue library. ResolveScope must use a
// trusted identity binding, not arbitrary tenant IDs in the job body.
type Delivery interface {
	Input() Input
	ResolveScope(context.Context) (pi.Scope, error)
	Ack(context.Context) error
}

func (h Host) Consume(ctx context.Context, delivery Delivery) error {
	scope, e := delivery.ResolveScope(ctx)
	if e != nil {
		return e
	}
	s, e := h.RunOrResume(ctx, scope, delivery.Input())
	if e != nil {
		return e
	}
	if !s.Status.Terminal() {
		return pi.ErrBusy
	}
	return delivery.Ack(ctx)
}

// ResumePending is called by a host task scheduler with trusted Scope/run IDs.
// Invocation cancellation is separate from durable Runtime.Terminate.
func (h Host) ResumePending(ctx context.Context, scope pi.Scope, ids []string) error {
	for _, id := range ids {
		if e := ctx.Err(); e != nil {
			return e
		}
		s, e := h.Store.Load(ctx, scope, id)
		if e != nil {
			return e
		}
		if s.Status.Terminal() || s.Status == pi.RunWaiting {
			continue
		}
		if _, e = h.Runtime.Resume(ctx, scope, id); e != nil && !errors.Is(e, pi.ErrBusy) {
			return e
		}
	}
	return nil
}
