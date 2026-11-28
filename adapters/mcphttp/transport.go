package mcphttp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	pi "github.com/qdxiao/pi-go"
)

// Errors intentionally omit response bodies, endpoints and auth headers.
type HTTPError struct{ Status int }

func (e *HTTPError) Error() string { return fmt.Sprintf("MCP HTTP status %d", e.Status) }

type RPCError struct{ Code int }

func (e *RPCError) Error() string { return fmt.Sprintf("MCP JSON-RPC error %d", e.Code) }

type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (c *Client) request(ctx context.Context, scope pi.Scope, s *session, method string, data []byte, lastID string) (*http.Response, error) {
	req, e := http.NewRequestWithContext(ctx, method, c.options.Endpoint, bytes.NewReader(data))
	if e != nil {
		return nil, e
	}
	if c.options.Headers != nil {
		headers, e := c.options.Headers(ctx, scope)
		if e != nil {
			return nil, e
		}
		req.Header = headers.Clone()
		if req.Header == nil {
			req.Header = make(http.Header)
		}
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Content-Type", "application/json")
	if s.id != "" {
		req.Header.Set("Mcp-Session-Id", s.id)
	} else {
		req.Header.Del("Mcp-Session-Id")
	}
	if s.protocol != "" {
		req.Header.Set("Mcp-Protocol-Version", s.protocol)
	} else {
		req.Header.Del("Mcp-Protocol-Version")
	}
	if lastID != "" {
		req.Header.Set("Last-Event-Id", lastID)
	} else {
		req.Header.Del("Last-Event-Id")
	}
	resp, e := c.options.Client.Do(req)
	if e != nil {
		return nil, e
	}
	if resp.StatusCode == 404 && s.id != "" {
		resp.Body.Close()
		s.id = ""
		s.ready = false
		s.protocol = ""
		return nil, ErrSessionExpired
	}
	return resp, nil
}
func (c *Client) notify(ctx context.Context, scope pi.Scope, s *session, method string, params any) error {
	message := map[string]any{"jsonrpc": "2.0", "method": method}
	if params != nil {
		message["params"] = params
	}
	data, e := json.Marshal(message)
	if e != nil {
		return e
	}
	resp, e := c.request(ctx, scope, s, http.MethodPost, data, "")
	if e != nil {
		return e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 202 {
		return &HTTPError{Status: resp.StatusCode}
	}
	return nil
}
func (c *Client) rpc(ctx context.Context, scope pi.Scope, s *session, method string, params any, cancellable bool) (raw json.RawMessage, err error) {
	id := c.ids.Add(1)
	expected := strconv.FormatUint(id, 10)
	defer func() {
		if cancellable && ctx.Err() != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			_ = c.notify(cleanup, scope, s, "notifications/cancelled", map[string]any{"requestId": id, "reason": "client context ended"})
		}
	}()
	data, e := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if e != nil {
		return nil, e
	}
	resp, e := c.request(ctx, scope, s, http.MethodPost, data, "")
	if e != nil {
		return nil, e
	}
	lastID := ""
	retry := time.Duration(0)
	remaining := c.options.MaxResponseBytes
	for attempt := 0; ; attempt++ {
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			return nil, &HTTPError{Status: resp.StatusCode}
		}
		if method == "initialize" && s.id == "" {
			assigned := resp.Header.Get("Mcp-Session-Id")
			for _, v := range assigned {
				if v < 0x21 || v > 0x7e {
					resp.Body.Close()
					return nil, fmt.Errorf("%w: invalid MCP session id", pi.ErrInvalidInput)
				}
			}
			s.id = assigned
		}
		contentType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
		var result json.RawMessage
		var complete bool
		if contentType == "application/json" {
			body, e := io.ReadAll(io.LimitReader(resp.Body, int64(remaining)+1))
			resp.Body.Close()
			if e != nil {
				return nil, e
			}
			if len(body) > remaining {
				return nil, fmt.Errorf("%w: MCP response limit", pi.ErrBudget)
			}
			result, complete, e = c.message(ctx, scope, s, body, expected)
			if e != nil {
				return nil, e
			}
			if !complete {
				return nil, fmt.Errorf("%w: missing MCP response", pi.ErrInvalidState)
			}
			return result, nil
		} else if contentType == "text/event-stream" {
			result, complete, e = c.readStream(ctx, scope, s, resp.Body, expected, &lastID, &retry, &remaining)
			resp.Body.Close()
			if e != nil && !errors.Is(e, io.ErrUnexpectedEOF) {
				return nil, e
			}
			if complete {
				return result, nil
			}
		} else {
			resp.Body.Close()
			return nil, fmt.Errorf("%w: MCP response content type", pi.ErrUnsupported)
		}
		if attempt >= c.options.ResumeAttempts || lastID == "" {
			return nil, io.ErrUnexpectedEOF
		}
		if retry > 0 {
			timer := time.NewTimer(retry)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}
		// Resume only the response stream; never repeat an ambiguous tool POST.
		resp, e = c.request(ctx, scope, s, http.MethodGet, nil, lastID)
		if e != nil {
			return nil, e
		}
	}
}
func (c *Client) message(ctx context.Context, scope pi.Scope, s *session, body []byte, expected string) (json.RawMessage, bool, error) {
	if e := pi.ValidateJSON(body); e != nil {
		return nil, false, e
	}
	var msg envelope
	if e := json.Unmarshal(body, &msg); e != nil {
		return nil, false, e
	}
	if msg.JSONRPC != "2.0" {
		return nil, false, pi.ErrInvalidState
	}
	if msg.Method != "" {
		if len(msg.ID) > 0 {
			response := map[string]any{"jsonrpc": "2.0", "id": msg.ID}
			if msg.Method == "ping" {
				response["result"] = map[string]any{}
			} else {
				response["error"] = map[string]any{"code": -32601, "message": "client capability not supported"}
			}
			data, e := json.Marshal(response)
			if e != nil {
				return nil, false, e
			}
			resp, e := c.request(ctx, scope, s, http.MethodPost, data, "")
			if e != nil {
				return nil, false, e
			}
			resp.Body.Close()
			if resp.StatusCode != 202 {
				return nil, false, &HTTPError{Status: resp.StatusCode}
			}
		} else if c.options.Notification != nil {
			c.options.Notification(ctx, scope, msg.Method, append(json.RawMessage(nil), msg.Params...))
		}
		return nil, false, nil
	}
	if string(msg.ID) != expected {
		return nil, false, fmt.Errorf("%w: mismatched MCP request id", pi.ErrInvalidState)
	}
	if msg.Error != nil {
		if len(msg.Result) > 0 {
			return nil, false, pi.ErrInvalidState
		}
		return nil, false, &RPCError{Code: msg.Error.Code}
	}
	if len(msg.Result) == 0 || string(msg.Result) == "null" {
		return nil, false, pi.ErrInvalidState
	}
	return msg.Result, true, nil
}
func (c *Client) readStream(ctx context.Context, scope pi.Scope, s *session, reader io.Reader, expected string, lastID *string, retry *time.Duration, remaining *int) (json.RawMessage, bool, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), c.options.MaxResponseBytes)
	var data []string
	size := 0
	eventID := *lastID
	first := true
	for scanner.Scan() {
		line := scanner.Text()
		if first {
			line = strings.TrimPrefix(line, "\ufeff")
			first = false
		}
		*remaining -= len(line) + 1
		if *remaining < 0 {
			return nil, false, fmt.Errorf("%w: MCP SSE limit", pi.ErrBudget)
		}
		if e := ctx.Err(); e != nil {
			return nil, false, e
		}
		if line == "" {
			*lastID = eventID
			if len(data) > 0 {
				body := strings.Join(data, "\n")
				data = nil
				size = 0
				if strings.TrimSpace(body) != "" {
					result, done, e := c.message(ctx, scope, s, []byte(body), expected)
					if done || e != nil {
						return result, done, e
					}
				}
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "data":
			size += len(value)
			if size > c.options.MaxResponseBytes {
				return nil, false, pi.ErrBudget
			}
			data = append(data, value)
		case "id":
			if strings.ContainsAny(value, "\x00\r\n") {
				return nil, false, pi.ErrInvalidInput
			}
			eventID = value
		case "retry":
			n, e := strconv.ParseUint(value, 10, 32)
			if e == nil {
				*retry = time.Duration(n) * time.Millisecond
			}
		}
	}
	if e := scanner.Err(); e != nil {
		return nil, false, e
	}
	return nil, false, io.ErrUnexpectedEOF
}
