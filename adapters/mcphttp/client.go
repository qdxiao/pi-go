// Package mcphttp implements remote MCP Streamable HTTP. It never starts a
// process, follows model-selected URLs, or advertises local roots/sampling.
package mcphttp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pi "github.com/qdxiao/pi-go"
)

var ErrSessionExpired = errors.New("MCP session expired; explicit recovery required")

type Headers func(context.Context, pi.Scope) (http.Header, error)
type Options struct {
	Endpoint, Prefix, ServerVersion            string
	Client                                     *http.Client
	Headers                                    Headers
	AllowHTTP                                  bool
	Timeout                                    time.Duration
	MaxResponseBytes, MaxTools, ResumeAttempts int
	// Notification runs synchronously and must be concurrency-safe and bounded.
	Notification func(context.Context, pi.Scope, string, json.RawMessage)
}
type Client struct {
	options  Options
	mu       sync.Mutex
	sessions map[string]*session
	ids      atomic.Uint64
}
type session struct {
	gate         chan struct{}
	id, protocol string
	ready        bool
	tools        bool
}

func New(options Options) (*Client, error) {
	u, e := url.Parse(options.Endpoint)
	if e != nil || u == nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && !(options.AllowHTTP && u.Scheme == "http")) {
		return nil, fmt.Errorf("%w: invalid MCP endpoint", pi.ErrInvalidInput)
	}
	if options.Prefix == "" || options.ServerVersion == "" || strings.ContainsAny(options.Prefix, " /\\\r\n") {
		return nil, fmt.Errorf("%w: host prefix and deployment version required", pi.ErrInvalidInput)
	}
	if options.Timeout == 0 {
		options.Timeout = 90 * time.Second
	}
	if options.MaxResponseBytes == 0 {
		options.MaxResponseBytes = 8 << 20
	}
	if options.MaxTools == 0 {
		options.MaxTools = 1024
	}
	if options.Timeout < 0 || options.MaxResponseBytes < 1 || options.MaxTools < 1 || options.ResumeAttempts < 0 || options.ResumeAttempts > 8 {
		return nil, pi.ErrInvalidInput
	}
	if options.Client == nil {
		options.Client = &http.Client{}
	}
	copyClient := *options.Client
	// Redirects must not move scoped credentials to another endpoint.
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	options.Client = &copyClient
	return &Client{options: options, sessions: map[string]*session{}}, nil
}
func (c *Client) get(scope pi.Scope) *session {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := pi.ScopeKey(scope)
	s := c.sessions[key]
	if s == nil {
		s = &session{gate: make(chan struct{}, 1)}
		s.gate <- struct{}{}
		c.sessions[key] = s
	}
	return s
}
func lock(ctx context.Context, s *session) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.gate:
		return nil
	}
}
func unlock(s *session) { s.gate <- struct{}{} }
func (c *Client) initialize(ctx context.Context, scope pi.Scope, s *session) error {
	if s.ready {
		return nil
	}
	result, e := c.rpc(ctx, scope, s, "initialize", map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "pi-go", "version": "0.4.0"}}, false)
	if e != nil {
		return e
	}
	var init struct {
		Protocol     string                     `json:"protocolVersion"`
		Capabilities map[string]json.RawMessage `json:"capabilities"`
	}
	if e = json.Unmarshal(result, &init); e != nil {
		return e
	}
	switch init.Protocol {
	case "2025-11-25", "2025-06-18", "2025-03-26":
	default:
		s.id = ""
		return fmt.Errorf("%w: MCP protocol version", pi.ErrUnsupported)
	}
	s.protocol = init.Protocol
	if e = c.notify(ctx, scope, s, "notifications/initialized", nil); e != nil {
		s.id = ""
		s.protocol = ""
		return e
	}
	cap, ok := init.Capabilities["tools"]
	s.tools = ok && string(cap) != "null"
	s.ready = true
	return nil
}

type remoteTool struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Execution    struct {
		TaskSupport string `json:"taskSupport"`
	} `json:"execution"`
}

func (c *Client) version(t remoteTool) string {
	data, _ := json.Marshal(t)
	sum := sha256.Sum256(append([]byte(c.options.ServerVersion+"\x00"), data...))
	return hex.EncodeToString(sum[:])
}
func (c *Client) discover(ctx context.Context, scope pi.Scope, s *session) ([]pi.Tool, error) {
	if !s.tools {
		return nil, fmt.Errorf("%w: MCP server has no tools capability", pi.ErrUnsupported)
	}
	var out []pi.Tool
	cursor := ""
	seen := map[string]bool{}
	names := map[string]bool{}
	for {
		params := map[string]string{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		raw, e := c.rpc(ctx, scope, s, "tools/list", params, true)
		if e != nil {
			return nil, e
		}
		var page struct {
			Tools []remoteTool `json:"tools"`
			Next  string       `json:"nextCursor"`
		}
		if e = json.Unmarshal(raw, &page); e != nil {
			return nil, e
		}
		for _, t := range page.Tools {
			if t.Name == "" || names[t.Name] || len(out) >= c.options.MaxTools {
				return nil, fmt.Errorf("%w: invalid/oversized MCP catalog", pi.ErrInvalidInput)
			}
			names[t.Name] = true
			if e = pi.ValidateJSON(t.InputSchema); e != nil {
				return nil, e
			}
			if len(t.InputSchema) == 0 || strings.TrimSpace(string(t.InputSchema))[0] != '{' {
				return nil, pi.ErrInvalidInput
			}
			if t.Execution.TaskSupport == "required" {
				continue
			}
			out = append(out, pi.Tool{Name: c.options.Prefix + t.Name, Description: t.Description, Parameters: append(json.RawMessage(nil), t.InputSchema...), Version: c.version(t)})
		}
		if page.Next == "" {
			return out, nil
		}
		if seen[page.Next] || len(seen) >= c.options.MaxTools {
			return nil, fmt.Errorf("%w: repeated MCP cursor", pi.ErrInvalidInput)
		}
		seen[page.Next] = true
		cursor = page.Next
	}
}
func (c *Client) Tools(ctx context.Context, scope pi.Scope) ([]pi.Tool, error) {
	ctx, cancel := context.WithTimeout(ctx, c.options.Timeout)
	defer cancel()
	s := c.get(scope)
	if e := lock(ctx, s); e != nil {
		return nil, e
	}
	defer unlock(s)
	for attempt := 0; attempt < 2; attempt++ {
		if e := c.initialize(ctx, scope, s); e != nil {
			return nil, e
		}
		tools, e := c.discover(ctx, scope, s)
		if errors.Is(e, ErrSessionExpired) && attempt == 0 {
			continue
		}
		return tools, e
	}
	return nil, ErrSessionExpired
}
func (c *Client) Execute(ctx context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
	ctx, cancel := context.WithTimeout(ctx, c.options.Timeout)
	defer cancel()
	s := c.get(tc.Scope)
	if e := lock(ctx, s); e != nil {
		return pi.ToolResult{}, e
	}
	defer unlock(s)
	if e := c.initialize(ctx, tc.Scope, s); e != nil {
		return pi.ToolResult{}, e
	}
	// Verify the current server declaration against the durable Run declaration.
	// Deployment version is supplied by the host; behavioral compatibility still
	// belongs to the downstream service.
	tools, e := c.discover(ctx, tc.Scope, s)
	if e != nil {
		return pi.ToolResult{}, e
	}
	valid := false
	for _, t := range tools {
		if t.Name == tc.Call.Name && t.Version == tc.Definition.Version && pi.EqualJSON(t.Parameters, tc.Definition.Parameters) {
			valid = true
			break
		}
	}
	if !valid {
		return pi.ToolResult{Content: "MCP tool schema/deployment no longer matches the pinned Run declaration", IsError: true}, nil
	}
	if e = pi.ValidateJSON(tc.Call.Arguments); e != nil {
		return pi.ToolResult{Content: "invalid tool arguments", IsError: true}, nil
	}
	params := map[string]any{"name": strings.TrimPrefix(tc.Call.Name, c.options.Prefix), "arguments": tc.Call.Arguments, "_meta": map[string]any{"pi-go/run-id": tc.RunID, "pi-go/call-id": tc.Call.ID, "pi-go/fence": tc.Fence}}
	raw, e := c.rpc(ctx, tc.Scope, s, "tools/call", params, true)
	if e != nil {
		return pi.ToolResult{}, e
	}
	var result struct {
		Content    []json.RawMessage `json:"content"`
		Structured json.RawMessage   `json:"structuredContent"`
		IsError    bool              `json:"isError"`
	}
	if e = json.Unmarshal(raw, &result); e != nil {
		return pi.ToolResult{}, e
	}
	// Preserve every content kind as inert JSON. No URI in an MCP result is
	// fetched automatically. Host transforms may turn media into artifact refs.
	return pi.ToolResult{Content: string(raw), IsError: result.IsError}, nil
}
func (c *Client) Close(ctx context.Context, scope pi.Scope) error {
	ctx, cancel := context.WithTimeout(ctx, c.options.Timeout)
	defer cancel()
	s := c.get(scope)
	if e := lock(ctx, s); e != nil {
		return e
	}
	defer unlock(s)
	defer func() { s.ready = false; s.id = ""; s.protocol = "" }()
	if s.id == "" {
		return nil
	}
	resp, e := c.request(ctx, scope, s, http.MethodDelete, nil, "")
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode == 405 || resp.StatusCode == 404 || resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return &HTTPError{Status: resp.StatusCode}
}

var _ pi.ToolExecutor = (*Client)(nil)
