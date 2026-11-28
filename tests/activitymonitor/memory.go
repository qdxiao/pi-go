package activitymonitor

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"sync"

	pi "github.com/qdxiao/pi-go"
)

type groupKey struct {
	scope pi.Scope
	group string
}
type groupData struct {
	View View
	Last Analysis
}
type MemoryStore struct {
	mu     sync.Mutex
	groups map[groupKey]groupData
}

func NewMemoryStore() *MemoryStore { return &MemoryStore{groups: make(map[groupKey]groupData)} }
func copyJSON[T any](v T) T {
	b, _ := json.Marshal(v)
	var out T
	_ = json.Unmarshal(b, &out)
	return out
}
func (s *MemoryStore) Append(ctx context.Context, scope pi.Scope, group string, msgs []ChatMessage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if group == "" {
		return errors.New("group ID required")
	}
	k := groupKey{scope, group}
	data := copyJSON(s.groups[k])
	known := map[string]ChatMessage{}
	for _, m := range data.View.Messages {
		known[m.ID] = m
	}
	changed := false
	for _, m := range msgs {
		if m.ID == "" || m.SenderID == "" || m.Time.IsZero() {
			return errors.New("message ID, sender and timestamp required")
		}
		if old, ok := known[m.ID]; ok {
			// JSON round trips strip monotonic clocks and location metadata.
			// Message identity compares instants, not time.Time internals.
			if old.Time.Equal(m.Time) {
				old.Time = m.Time
			}
			if !reflect.DeepEqual(old, m) {
				return errors.New("message ID reused with different content")
			}
			continue
		}
		known[m.ID] = m
		data.View.Messages = append(data.View.Messages, m)
		data.View.PendingIDs = append(data.View.PendingIDs, m.ID)
		changed = true
	}
	if changed {
		sort.SliceStable(data.View.Messages, func(i, j int) bool {
			a, b := data.View.Messages[i], data.View.Messages[j]
			if a.Time.Equal(b.Time) {
				return a.ID < b.ID
			}
			return a.Time.Before(b.Time)
		})
		data.View.Version++
	}
	s.groups[k] = data
	return nil
}
func (s *MemoryStore) View(ctx context.Context, scope pi.Scope, group string) (View, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return View{}, err
	}
	return copyJSON(s.groups[groupKey{scope, group}].View), nil
}
func (s *MemoryStore) Commit(ctx context.Context, scope pi.Scope, group string, version uint64, a Analysis) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	k := groupKey{scope, group}
	data := s.groups[k]
	if data.View.Version != version {
		return pi.ErrConflict
	}
	data = copyJSON(data)
	a = copyJSON(a)
	for _, activity := range a.Activities {
		found := false
		for i, old := range data.View.Activities {
			if old.ID == activity.ID {
				data.View.Activities[i] = activity
				found = true
				break
			}
		}
		if !found {
			data.View.Activities = append(data.View.Activities, activity)
		}
	}
	data.Last = copyJSON(a)
	data.View.PendingIDs = nil
	data.View.Version++
	s.groups[k] = data
	return nil
}

// SetGlossary is an administrative helper, not a tool available to the model.
func (s *MemoryStore) SetGlossary(scope pi.Scope, group string, terms map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := groupKey{scope, group}
	data := s.groups[k]
	data.View.Glossary = copyJSON(terms)
	data.View.Version++
	s.groups[k] = data
}
func (s *MemoryStore) Last(scope pi.Scope, group string) Analysis {
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyJSON(s.groups[groupKey{scope, group}].Last)
}
