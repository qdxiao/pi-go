package pi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

type ResourceKind string

const (
	ResourceInstruction ResourceKind = "instruction"
	ResourceSkill       ResourceKind = "skill"
	ResourcePrompt      ResourceKind = "prompt"
	ResourceAttachment  ResourceKind = "attachment"
)

type ManifestEntry struct {
	ID, Description   string
	Kind              ResourceKind
	Ref               ResourceRef
	Hash, ContentType string
	Priority          int
	RequiredTools     []string
}

// ResourceManifest is host-owned. Higher priority entries are appended later;
// this ordering is not an authorization or conflict-resolution security rule.
type ResourceManifest struct {
	Version uint
	Entries []ManifestEntry
}

func (m ResourceManifest) Clone() ResourceManifest {
	m.Entries = slices.Clone(m.Entries)
	for i := range m.Entries {
		m.Entries[i].RequiredTools = slices.Clone(m.Entries[i].RequiredTools)
	}
	return m
}
func (m ResourceManifest) Skills() []ManifestEntry {
	var out []ManifestEntry
	for _, e := range m.Clone().Entries {
		if e.Kind == ResourceSkill {
			out = append(out, e)
		}
	}
	return out
}
func ContentHash(content []byte) string {
	sum := sha256.Sum256(content)
	return "sha256:" + hex.EncodeToString(sum[:])
}
func validHash(hash string) bool {
	if !strings.HasPrefix(hash, "sha256:") || len(hash) != 71 {
		return false
	}
	_, e := hex.DecodeString(hash[7:])
	return e == nil && strings.ToLower(hash) == hash
}
func validateManifest(m *ResourceManifest, selected []string) error {
	if m == nil {
		if len(selected) > 0 {
			return ErrInvalidInput
		}
		return nil
	}
	if m.Version != 1 {
		return ErrUnsupported
	}
	ids := map[string]ResourceKind{}
	for _, entry := range m.Entries {
		if entry.ID == "" || entry.Ref.URI == "" || entry.Ref.Version == "" || !validHash(entry.Hash) {
			return fmt.Errorf("%w: manifest requires identity, immutable version and SHA256", ErrInvalidInput)
		}
		if _, exists := ids[entry.ID]; exists {
			return fmt.Errorf("%w: duplicate resource id", ErrInvalidInput)
		}
		ids[entry.ID] = entry.Kind
		switch entry.Kind {
		case ResourceInstruction, ResourceSkill, ResourcePrompt:
		case ResourceAttachment:
			if entry.ContentType == "" {
				return ErrInvalidInput
			}
		default:
			return ErrInvalidInput
		}
	}
	seen := map[string]bool{}
	for _, id := range selected {
		if ids[id] != ResourceSkill || seen[id] {
			return fmt.Errorf("%w: unknown/duplicate Skill selection", ErrInvalidInput)
		}
		seen[id] = true
	}
	return nil
}
func checkResource(ref ResourceRef, resource Resource, maxBytes int) (Resource, error) {
	if resource.Ref.URI != ref.URI || (ref.Version != "" && resource.Ref.Version != ref.Version) {
		return Resource{}, fmt.Errorf("%w: resource version/URI mismatch", ErrInvalidState)
	}
	if len(resource.Content) > maxBytes {
		return Resource{}, fmt.Errorf("%w: resource size limit", ErrBudget)
	}
	hash := ContentHash([]byte(resource.Content))
	if resource.Hash != "" && resource.Hash != hash {
		return Resource{}, fmt.Errorf("%w: resource hash mismatch", ErrInvalidState)
	}
	resource.Hash = hash
	if resource.Ref.Version == "" {
		resource.Ref.Version = hash
	}
	return resource, nil
}

// RenderPrompt only supports {{name}} substitutions with explicit string values.
// It cannot execute functions, access files, fetch URLs or discover variables.
func RenderPrompt(source string, variables map[string]string, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		return "", ErrInvalidInput
	}
	var out strings.Builder
	for {
		start := strings.Index(source, "{{")
		if start < 0 {
			if out.Len()+len(source) > maxBytes {
				return "", ErrBudget
			}
			out.WriteString(source)
			return out.String(), nil
		}
		if out.Len()+start > maxBytes {
			return "", ErrBudget
		}
		out.WriteString(source[:start])
		source = source[start+2:]
		end := strings.Index(source, "}}")
		if end < 0 {
			return "", fmt.Errorf("%w: unclosed template variable", ErrInvalidInput)
		}
		name := strings.TrimSpace(source[:end])
		if name == "" || strings.ContainsAny(name, "{} .()\t\r\n") {
			return "", fmt.Errorf("%w: invalid template variable", ErrInvalidInput)
		}
		value, ok := variables[name]
		if !ok {
			return "", fmt.Errorf("%w: missing template variable %s", ErrInvalidInput, name)
		}
		if out.Len()+len(value) > maxBytes {
			return "", ErrBudget
		}
		out.WriteString(value)
		source = source[end+2:]
	}
}
func (r *Runtime) resolveResources(ctx context.Context, s Snapshot) (Snapshot, error) {
	next := s.Clone()
	limit := r.cfg.MaxResourceBytes
	load := func(ref ResourceRef) (Resource, error) {
		if r.cfg.Resources == nil {
			return Resource{}, errors.New("resource resolver unavailable")
		}
		resource, e := r.cfg.Resources.Resolve(ctx, s.Scope, ref)
		if e != nil {
			return Resource{}, e
		}
		return checkResource(ref, resource, limit)
	}
	appendContent := func(content string) error {
		if len(next.Instructions)+len(content)+2 > r.cfg.MaxInstructionBytes {
			return ErrBudget
		}
		next.Instructions += "\n\n" + content
		return nil
	}
	for _, ref := range s.ResourceRefs {
		resource, e := load(ref)
		if e != nil {
			return s, e
		}
		next.Resources = append(next.Resources, resource)
		if e = appendContent(resource.Content); e != nil {
			return s, e
		}
	}
	if s.Manifest != nil {
		entries := s.Manifest.Clone().Entries
		sort.SliceStable(entries, func(i, j int) bool { return entries[i].Priority < entries[j].Priority })
		selected := map[string]bool{}
		for _, id := range s.SelectedSkills {
			selected[id] = true
		}
		for _, entry := range entries {
			if entry.Kind == ResourceAttachment || entry.Kind == ResourceSkill && !selected[entry.ID] {
				continue
			}
			resource, e := load(entry.Ref)
			if e != nil {
				return s, e
			}
			if resource.Hash != entry.Hash {
				return s, fmt.Errorf("%w: manifest content hash mismatch", ErrInvalidState)
			}
			next.Resources = append(next.Resources, resource)
			content := resource.Content
			if entry.Kind == ResourcePrompt {
				content, e = RenderPrompt(content, maps.Clone(s.ResourceVariables), limit)
				if e != nil {
					return s, e
				}
			}
			if e = appendContent(content); e != nil {
				return s, e
			}
		}
	}
	next.ResourcesReady = true
	return next, nil
}
func attachManifest(messages []Message, m *ResourceManifest) ([]Message, error) {
	messages = CloneMessages(messages)
	if m == nil {
		return messages, nil
	}
	index := -1
	for i := range messages {
		if messages[i].Role == RoleUser {
			index = i
		}
	}
	for _, entry := range m.Entries {
		if entry.Kind != ResourceAttachment {
			continue
		}
		if index < 0 {
			return nil, fmt.Errorf("%w: attachment requires user input", ErrInvalidInput)
		}
		kind := ContentArtifact
		if strings.HasPrefix(entry.ContentType, "image/") {
			kind = ContentImage
		}
		messages[index].Version = CurrentMessageVersion
		messages[index].Blocks = append(messages[index].Blocks, ContentBlock{Type: kind, Reference: &Artifact{URI: entry.Ref.URI, Version: entry.Ref.Version, Hash: entry.Hash, ContentType: entry.ContentType}})
	}
	return messages, nil
}
