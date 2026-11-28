package pi

import (
	"maps"
	"slices"
)

// Clone methods never serialize. They preserve raw bytes, versions, nil values
// and every nested ownership boundary without swallowing serialization errors.
func (c ToolCall) Clone() ToolCall { c.Arguments = slices.Clone(c.Arguments); return c }
func (m Message) Clone() Message {
	if m.Usage != nil {
		u := *m.Usage
		m.Usage = &u
	}
	if m.Model != nil {
		info := *m.Model
		m.Model = &info
	}
	m.ProviderData = maps.Clone(m.ProviderData)
	for k, v := range m.ProviderData {
		m.ProviderData[k] = slices.Clone(v)
	}
	m.Blocks = slices.Clone(m.Blocks)
	for i, b := range m.Blocks {
		if b.Reference != nil {
			a := *b.Reference
			m.Blocks[i].Reference = &a
		}
	}
	m.ToolCalls = slices.Clone(m.ToolCalls)
	for i := range m.ToolCalls {
		m.ToolCalls[i] = m.ToolCalls[i].Clone()
	}
	return m
}
func CloneMessages(v []Message) []Message {
	v = slices.Clone(v)
	for i := range v {
		v[i] = v[i].Clone()
	}
	return v
}
func CloneTools(v []Tool) []Tool {
	v = slices.Clone(v)
	for i := range v {
		v[i].Parameters = slices.Clone(v[i].Parameters)
	}
	return v
}
func (s Snapshot) Clone() Snapshot {
	s.Loop = s.Loop.Clone()
	s.Journal = slices.Clone(s.Journal)
	s.Approvals = slices.Clone(s.Approvals)
	s.Decisions = slices.Clone(s.Decisions)
	s.Forecasts = slices.Clone(s.Forecasts)
	s.Costs = slices.Clone(s.Costs)
	if s.Manifest != nil {
		m := s.Manifest.Clone()
		s.Manifest = &m
	}
	s.SelectedSkills = slices.Clone(s.SelectedSkills)
	s.ResourceVariables = maps.Clone(s.ResourceVariables)
	if s.Prepared != nil {
		p := s.Prepared.Clone()
		s.Prepared = &p
	}
	s.ContextHistory = slices.Clone(s.ContextHistory)
	for i := range s.ContextHistory {
		s.ContextHistory[i] = s.ContextHistory[i].Clone()
	}
	s.SteeredIDs = slices.Clone(s.SteeredIDs)
	s.Metadata = maps.Clone(s.Metadata)
	s.ResourceRefs = slices.Clone(s.ResourceRefs)
	s.Resources = slices.Clone(s.Resources)
	s.Messages = CloneMessages(s.Messages)
	s.Tools = CloneTools(s.Tools)
	s.Calls = slices.Clone(s.Calls)
	for i, c := range s.Calls {
		s.Calls[i].Call = c.Call.Clone()
		if c.Result != nil {
			r := *c.Result
			s.Calls[i].Result = &r
		}
	}
	return s
}
func (r ModelRequest) Clone() ModelRequest {
	r.Metadata = maps.Clone(r.Metadata)
	r.Messages = CloneMessages(r.Messages)
	r.Tools = CloneTools(r.Tools)
	return r
}
func (t ToolContext) Clone() ToolContext {
	t.Definition = CloneTools([]Tool{t.Definition})[0]
	t.Metadata = maps.Clone(t.Metadata)
	t.Call = t.Call.Clone()
	return t
}

func (p PreparedContext) Clone() PreparedContext {
	p.Request = p.Request.Clone()
	p.Sources = slices.Clone(p.Sources)
	return p
}
