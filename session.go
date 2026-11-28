package pi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
)

const CurrentSessionVersion uint = 1

type Entry struct {
	ID, ParentID, RunID string
	Message             Message
}
type Branch struct{ ID, Head, ActiveRun string }
type InputStatus string

const (
	InputQueued   InputStatus = "queued"
	InputConsumed InputStatus = "consumed"
)

type QueuedInput struct {
	Mode                InputMode
	ID, BranchID, RunID string
	Status              InputStatus
	Request             Request
}
type Session struct {
	Version      uint
	Scope        Scope
	ID           string
	Revision     uint64
	Closed       bool
	ActiveBranch string
	Metadata     map[string]string
	Branches     map[string]Branch
	Entries      []Entry
	Inputs       []QueuedInput
	Compactions  []Compaction
}

// SessionStore is a cohesive optional persistence capability. CreateSessionRun
// atomically admits input, claims a branch and creates a Run. Save on any Run
// with SessionID must atomically append entries and advance/release that branch.
type SessionStore interface {
	StateStore
	CreateSession(context.Context, Session) error
	LoadSession(context.Context, Scope, string) (Session, error)
	UpdateSession(context.Context, Session, uint64) error
	CreateSessionRun(context.Context, Snapshot, uint64) error
}

func NewSession(scope Scope, id string) Session {
	return Session{Version: CurrentSessionVersion, Scope: scope, ID: id, ActiveBranch: "main", Branches: map[string]Branch{"main": {ID: "main"}}}
}
func (s Session) Clone() Session {
	s.Compactions = slices.Clone(s.Compactions)
	for i := range s.Compactions {
		s.Compactions[i].Covered = slices.Clone(s.Compactions[i].Covered)
	}
	s.Metadata = maps.Clone(s.Metadata)
	s.Branches = maps.Clone(s.Branches)
	s.Entries = slices.Clone(s.Entries)
	for i := range s.Entries {
		s.Entries[i].Message = s.Entries[i].Message.Clone()
	}
	s.Inputs = slices.Clone(s.Inputs)
	for i := range s.Inputs {
		s.Inputs[i].Request = s.Inputs[i].Request.Clone()
	}
	return s
}
func (r Request) Clone() Request {
	r.LoopState = append(r.LoopState[:0:0], r.LoopState...)
	if r.Manifest != nil {
		m := r.Manifest.Clone()
		r.Manifest = &m
	}
	r.SelectedSkills = slices.Clone(r.SelectedSkills)
	r.ResourceVariables = maps.Clone(r.ResourceVariables)
	r.Messages = CloneMessages(r.Messages)
	r.Tools = CloneTools(r.Tools)
	r.Resources = slices.Clone(r.Resources)
	r.Metadata = maps.Clone(r.Metadata)
	return r
}

func SessionHistory(s Session, head string) ([]Message, error) {
	entries := map[string]Entry{}
	for _, e := range s.Entries {
		entries[e.ID] = e
	}
	seen := map[string]bool{}
	var history []Message
	for head != "" {
		if seen[head] {
			return nil, ErrInvalidState
		}
		seen[head] = true
		e, ok := entries[head]
		if !ok {
			return nil, ErrInvalidState
		}
		history = append(history, e.Message.Clone())
		head = e.ParentID
	}
	slices.Reverse(history)
	return history, nil
}
func ValidateSession(s Session) error {
	if e := validateCompactions(s); e != nil {
		return e
	}
	if s.Version != CurrentSessionVersion {
		return ErrUnsupported
	}
	if s.ID == "" || len(s.Branches) == 0 {
		return ErrInvalidState
	}
	if _, ok := s.Branches[s.ActiveBranch]; !ok {
		return ErrInvalidState
	}
	ids := map[string]bool{}
	for _, entry := range s.Entries {
		if entry.ID == "" || entry.RunID == "" || ids[entry.ID] || (entry.ParentID != "" && !ids[entry.ParentID]) {
			return ErrInvalidState
		}
		if e := ValidateMessage(entry.Message); e != nil {
			return errors.Join(ErrInvalidState, e)
		}
		ids[entry.ID] = true
	}
	for id, b := range s.Branches {
		if id == "" || b.ID != id || (b.Head != "" && !ids[b.Head]) || (s.Closed && b.ActiveRun != "") {
			return ErrInvalidState
		}
	}
	inputs := map[string]bool{}
	for _, input := range s.Inputs {
		if input.Request.MaxSteps < 0 || input.Request.MaxSteps > 100000 || !validLoopJSON(input.Request.LoopState, MaxLoopStateBytes) {
			return ErrInvalidState
		}
		if input.ID == "" || inputs[input.ID] || input.Request.ID == "" || input.Request.Scope != s.Scope || input.Request.SessionID != s.ID || input.Request.BranchID != input.BranchID || input.Request.InputID != input.ID {
			return ErrInvalidState
		}
		if _, ok := s.Branches[input.BranchID]; !ok {
			return ErrInvalidState
		}
		inputs[input.ID] = true
		if input.Mode != "" && input.Mode != InputFollowUp && input.Mode != InputSteer {
			return ErrInvalidState
		}
		if input.Status != InputQueued && input.Status != InputConsumed {
			return ErrInvalidState
		}
		if input.Status == InputConsumed && (input.RunID == "" || (input.Mode != InputSteer && input.RunID != input.Request.ID)) {
			return ErrInvalidState
		}
		if s.Closed && input.Status == InputQueued {
			return ErrInvalidState
		}
		if input.Status == InputQueued && input.RunID != "" {
			return ErrInvalidState
		}
		if e := validateSessionInput(input.Request.Messages); e != nil {
			return e
		}
		if e := validateManifest(input.Request.Manifest, input.Request.SelectedSkills); e != nil {
			return e
		}
		if e := validateBudget(input.Request.Budget); e != nil {
			return e
		}
	}
	return nil
}
func validateSessionInput(messages []Message) error {
	if len(messages) == 0 {
		return ErrInvalidInput
	}
	for _, m := range messages {
		if m.Role != RoleUser {
			return errors.New("session admission accepts user input only")
		}
		if e := ValidateMessage(m); e != nil {
			return e
		}
	}
	return nil
}

// ValidateSessionUpdate governs management updates. History and branch ownership
// may only change through atomic Run commits, not arbitrary session edits.
func ValidateSessionUpdate(before, after Session) error {
	if e := ValidateSession(after); e != nil {
		return e
	}
	if before.Scope != after.Scope || before.ID != after.ID || before.Revision != after.Revision || before.Closed {
		return ErrInvalidState
	}
	if !EqualJSON(before.Entries, after.Entries) {
		return ErrInvalidState
	}
	for id, b := range before.Branches {
		if after.Branches[id] != b {
			return ErrInvalidState
		}
	}
	for id, b := range after.Branches {
		if _, exists := before.Branches[id]; !exists && b.ActiveRun != "" {
			return ErrInvalidState
		}
	}
	if !immutableCompactions(before.Compactions, after.Compactions) {
		return ErrInvalidState
	}
	if len(after.Inputs) < len(before.Inputs) {
		return ErrInvalidState
	}
	for i, input := range before.Inputs {
		if !EqualJSON(input, after.Inputs[i]) {
			return ErrInvalidState
		}
	}
	for _, input := range after.Inputs[len(before.Inputs):] {
		if input.Status != InputQueued {
			return ErrInvalidState
		}
	}
	return nil
}
func entryID(s Session, run string, index int) string {
	return StorageKey(s.Scope, fmt.Sprintf("entry:%s:%d", StorageKey(Scope{ProjectID: s.ID}, run), index))
}
func appendEntries(s *Session, branchID, run string, messages []Message, offset int) error {
	b, ok := s.Branches[branchID]
	if !ok {
		return ErrNotFound
	}
	ids := map[string]bool{}
	for _, e := range s.Entries {
		ids[e.ID] = true
	}
	for i, m := range messages {
		id := entryID(*s, run, offset+i)
		if ids[id] {
			return ErrConflict
		}
		ids[id] = true
		s.Entries = append(s.Entries, Entry{ID: id, ParentID: b.Head, RunID: run, Message: m.Clone()})
		b.Head = id
	}
	s.Branches[branchID] = b
	return nil
}
func AdmitSessionRun(session Session, snapshot Snapshot) (Session, error) {
	if e := ValidateSession(session); e != nil {
		return Session{}, e
	}
	if e := ValidateSnapshot(snapshot); e != nil {
		return Session{}, e
	}
	if session.Closed {
		return Session{}, ErrTerminal
	}
	if snapshot.Scope != session.Scope || snapshot.SessionID != session.ID || snapshot.Status != RunReady {
		return Session{}, ErrInvalidState
	}
	b, ok := session.Branches[snapshot.BranchID]
	if !ok {
		return Session{}, ErrNotFound
	}
	if b.ActiveRun != "" {
		return Session{}, ErrBusy
	}
	if b.Head != snapshot.BaseHead {
		return Session{}, ErrConflict
	}
	history, e := SessionHistory(session, b.Head)
	if e != nil {
		return Session{}, e
	}
	if e := validateMessages(append(history, CloneMessages(snapshot.Messages)...)); e != nil {
		return Session{}, e
	}
	if e := validateSessionInput(snapshot.Messages); e != nil {
		return Session{}, e
	}
	updated := session.Clone()
	if snapshot.InputID != "" {
		found := false
		for i, input := range updated.Inputs {
			if input.ID == snapshot.InputID {
				expected := input.Request.Clone()
				if input.Mode == InputSteer {
					expected.ID = lateSteerRunID(session.Scope, session.ID, input.ID)
				}
				if input.Status != InputQueued || input.BranchID != snapshot.BranchID || !matchesQueued(expected, snapshot) {
					return Session{}, ErrConflict
				}
				updated.Inputs[i].Status = InputConsumed
				updated.Inputs[i].RunID = snapshot.ID
				found = true
				break
			}
		}
		if !found {
			return Session{}, ErrNotFound
		}
	}
	if e := appendEntries(&updated, snapshot.BranchID, snapshot.ID, snapshot.Messages, 0); e != nil {
		return Session{}, e
	}
	b = updated.Branches[snapshot.BranchID]
	b.ActiveRun = snapshot.ID
	updated.Branches[b.ID] = b
	updated.Revision++
	return updated, ValidateSession(updated)
}
func matchesQueued(r Request, s Snapshot) bool {
	maxSteps := r.MaxSteps
	if maxSteps == 0 {
		maxSteps = DefaultMaxSteps
	}
	if s.Loop != nil && (s.Loop.MaxSteps != maxSteps || !EqualJSON(r.LoopState, s.Loop.State)) {
		return false
	}
	messages, e := attachManifest(r.Messages, r.Manifest)
	if e != nil || !reflect.DeepEqual(r.Manifest, s.Manifest) || !slices.Equal(r.SelectedSkills, s.SelectedSkills) || !maps.Equal(r.ResourceVariables, s.ResourceVariables) || r.Budget != s.Budget {
		return false
	}
	r.Messages = messages
	return r.ID == s.ID && r.Instructions == s.Instructions && r.MaxTurns == s.MaxTurns && EqualJSON(r.Messages, s.Messages) && EqualJSON(r.Tools, s.Tools) && slices.Equal(r.Resources, s.ResourceRefs) && maps.Equal(r.Metadata, s.Metadata)
}
func ProjectSessionRun(session Session, before, after Snapshot) (Session, error) {
	if e := ValidateTransition(before, after); e != nil {
		return Session{}, e
	}
	if e := ValidateSession(session); e != nil {
		return Session{}, e
	}
	if session.Scope != after.Scope || session.ID != after.SessionID || session.Closed {
		return Session{}, ErrInvalidState
	}
	b, ok := session.Branches[after.BranchID]
	if !ok {
		return Session{}, ErrNotFound
	}
	if b.ActiveRun != after.ID {
		return Session{}, ErrBusy
	}
	updated := session.Clone()
	if e := consumeSteering(&updated, before, after); e != nil {
		return Session{}, e
	}
	if e := appendEntries(&updated, b.ID, after.ID, after.Messages[len(before.Messages):], len(before.Messages)); e != nil {
		return Session{}, e
	}
	if after.Status.Terminal() {
		b = updated.Branches[b.ID]
		b.ActiveRun = ""
		updated.Branches[b.ID] = b
	}
	updated.Revision++
	return updated, ValidateSession(updated)
}

type SessionQuery struct {
	After  string
	Limit  int
	Closed *bool
}
type SessionPage struct {
	Sessions []Session
	Next     string
}
type SessionAdmin interface {
	ListSessions(context.Context, Scope, SessionQuery) (SessionPage, error)
	DeleteSession(context.Context, Scope, string, uint64) error
}

func ValidateNewSession(s Session) error {
	if e := ValidateSession(s); e != nil {
		return e
	}
	if s.Revision != 0 || len(s.Entries) != 0 || len(s.Inputs) != 0 || len(s.Compactions) != 0 || s.Closed {
		return ErrInvalidState
	}
	for _, b := range s.Branches {
		if b.Head != "" || b.ActiveRun != "" {
			return ErrInvalidState
		}
	}
	return nil
}

type Sessions struct{ store SessionStore }

func NewSessions(store SessionStore) (*Sessions, error) {
	if nilInterface(store) {
		return nil, ErrInvalidInput
	}
	return &Sessions{store: store}, nil
}
func (s *Sessions) Create(ctx context.Context, scope Scope, id string) (Session, error) {
	v := NewSession(scope, id)
	if e := s.store.CreateSession(ctx, v); e != nil {
		return Session{}, e
	}
	return v, nil
}
func (s *Sessions) Load(ctx context.Context, scope Scope, id string) (Session, error) {
	return s.store.LoadSession(ctx, scope, id)
}
func (s *Sessions) Fork(ctx context.Context, scope Scope, id, branchID, head string) (Session, error) {
	v, e := s.store.LoadSession(ctx, scope, id)
	if e != nil {
		return Session{}, e
	}
	if branchID == "" {
		return Session{}, ErrInvalidInput
	}
	if _, ok := v.Branches[branchID]; ok {
		return Session{}, ErrConflict
	}
	if head == "" {
		head = v.Branches[v.ActiveBranch].Head
	}
	history, e := SessionHistory(v, head)
	if e != nil {
		return Session{}, e
	}
	// A fork may end on completed tool results, but not in a partial tool batch.
	if e = validateMessages(append(history, Message{Role: RoleUser, Content: "boundary check"})); e != nil {
		return Session{}, errors.Join(ErrInvalidState, e)
	}
	v.Branches[branchID] = Branch{ID: branchID, Head: head}
	if e = s.store.UpdateSession(ctx, v, v.Revision); e != nil {
		return Session{}, e
	}
	v.Revision++
	return v, nil
}
func (s *Sessions) Select(ctx context.Context, scope Scope, id, branchID string) (Session, error) {
	v, e := s.store.LoadSession(ctx, scope, id)
	if e != nil {
		return Session{}, e
	}
	if _, ok := v.Branches[branchID]; !ok {
		return Session{}, ErrNotFound
	}
	v.ActiveBranch = branchID
	if e = s.store.UpdateSession(ctx, v, v.Revision); e != nil {
		return Session{}, e
	}
	v.Revision++
	return v, nil
}
func (s *Sessions) Close(ctx context.Context, scope Scope, id string) error {
	v, e := s.store.LoadSession(ctx, scope, id)
	if e != nil {
		return e
	}
	for _, b := range v.Branches {
		if b.ActiveRun != "" {
			return ErrBusy
		}
	}
	for _, input := range v.Inputs {
		if input.Status == InputQueued {
			return ErrBusy
		}
	}
	v.Closed = true
	return s.store.UpdateSession(ctx, v, v.Revision)
}
func (s *Sessions) Enqueue(ctx context.Context, scope Scope, id, branchID, inputID string, req Request) error {
	v, e := s.store.LoadSession(ctx, scope, id)
	if e != nil {
		return e
	}
	if v.Closed {
		return ErrTerminal
	}
	if branchID == "" {
		branchID = v.ActiveBranch
	}
	if _, ok := v.Branches[branchID]; !ok {
		return ErrNotFound
	}
	if req.ID == "" || inputID == "" || req.MaxTurns < 0 {
		return ErrInvalidInput
	}
	if req.MaxTurns == 0 {
		req.MaxTurns = 20
	}
	if req.MaxSteps < 0 || req.MaxSteps > 100000 || !validLoopJSON(req.LoopState, MaxLoopStateBytes) {
		return ErrInvalidInput
	}
	if e = validateManifest(req.Manifest, req.SelectedSkills); e != nil {
		return e
	}
	if e = validateBudget(req.Budget); e != nil {
		return e
	}
	if e = validateSessionInput(req.Messages); e != nil {
		return e
	}
	if e = validateTools(req.Tools); e != nil {
		return e
	}
	req = req.Clone()
	req.Scope = scope
	req.SessionID = id
	req.BranchID = branchID
	req.InputID = inputID
	for _, input := range v.Inputs {
		if input.ID == inputID {
			if (input.Mode == "" || input.Mode == InputFollowUp) && EqualJSON(input.Request, req) {
				return nil
			}
			return ErrConflict
		}
	}
	v.Inputs = append(v.Inputs, QueuedInput{ID: inputID, BranchID: branchID, Mode: InputFollowUp, Status: InputQueued, Request: req})
	return s.store.UpdateSession(ctx, v, v.Revision)
}
func (r *Runtime) RunNext(ctx context.Context, scope Scope, id, branchID string) (Snapshot, error) {
	store, ok := r.cfg.Store.(SessionStore)
	if !ok {
		return Snapshot{}, ErrUnsupported
	}
	v, e := store.LoadSession(ctx, scope, id)
	if e != nil {
		return Snapshot{}, e
	}
	if branchID == "" {
		branchID = v.ActiveBranch
	}
	b, ok := v.Branches[branchID]
	if !ok {
		return Snapshot{}, ErrNotFound
	}
	if b.ActiveRun != "" {
		return Snapshot{}, ErrBusy
	}
	for _, input := range v.Inputs {
		if input.BranchID == branchID && input.Status == InputQueued {
			next := input.Request.Clone()
			if input.Mode == InputSteer {
				next.ID = lateSteerRunID(scope, id, input.ID)
			}
			return r.Run(ctx, next)
		}
	}
	return Snapshot{}, ErrNotFound
}
