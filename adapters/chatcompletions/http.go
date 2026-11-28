package chatcompletions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	pi "github.com/qdxiao/pi-go"
	"io"
	"net/http"
	"strconv"
	"time"
)

func (m *Model) Generate(ctx context.Context, r pi.ModelRequest, emit func(string)) (pi.Message, error) {
	return m.GenerateDetailed(ctx, r, func(d pi.ModelDelta) {
		if emit != nil && d.Kind == pi.DeltaText {
			emit(d.Text)
		}
	})
}
func (m *Model) GenerateDetailed(ctx context.Context, r pi.ModelRequest, emit func(pi.ModelDelta)) (pi.Message, error) {
	body, e := m.body(ctx, r)
	if e != nil {
		return pi.Message{}, e
	}
	key := m.opts.APIKey
	if m.opts.Credentials != nil {
		key, e = m.opts.Credentials(ctx, r.Scope)
		if e != nil {
			return pi.Message{}, e
		}
	}
	if key == "" {
		return pi.Message{}, pi.ErrPermission
	}
	if emit == nil {
		emit = func(pi.ModelDelta) {}
	}
	for attempt := 0; attempt < m.opts.MaxAttempts; attempt++ {
		if e = ctx.Err(); e != nil {
			return pi.Message{}, e
		}
		req, e := http.NewRequestWithContext(ctx, http.MethodPost, m.endpoint, bytes.NewReader(body))
		if e != nil {
			return pi.Message{}, e
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("X-Request-ID", pi.StorageKey(r.Scope, r.RunID))
		if m.opts.Streaming {
			req.Header.Set("Accept", "text/event-stream")
		}
		resp, e := m.client.Do(req)
		if e != nil {
			return pi.Message{}, e
		} // ambiguous transport errors are not auto-retried.
		if resp.StatusCode != http.StatusOK {
			failure := &APIError{Status: resp.StatusCode, RequestID: resp.Header.Get("X-Request-ID"), RetryAfter: retryAfter(resp.Header.Get("Retry-After"))}
			_ = resp.Body.Close()
			if failure.Retryable() && attempt+1 < m.opts.MaxAttempts {
				delay := m.opts.RetryDelay * time.Duration(1<<attempt)
				if failure.RetryAfter > delay {
					delay = failure.RetryAfter
				}
				if delay > time.Minute {
					delay = time.Minute
				}
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return pi.Message{}, ctx.Err()
				case <-timer.C:
				}
				continue
			}
			return pi.Message{}, failure
		}
		var result pi.Message
		if m.opts.Streaming {
			result, e = m.stream(resp.Body, emit)
		} else {
			var data []byte
			data, e = io.ReadAll(io.LimitReader(resp.Body, int64(m.opts.MaxResponseBytes)+1))
			if e == nil && len(data) > m.opts.MaxResponseBytes {
				e = ErrResponseSize
			}
			if e == nil {
				var wire response
				e = json.Unmarshal(data, &wire)
				if e == nil {
					result, e = m.decodeResponse(wire)
				}
			}
			if e == nil {
				if result.Content != "" {
					emit(pi.ModelDelta{Kind: pi.DeltaText, Text: result.Content})
				}
				if result.Reasoning != "" {
					emit(pi.ModelDelta{Kind: pi.DeltaReasoning, Text: result.Reasoning})
				}
				for i, c := range result.ToolCalls {
					emit(pi.ModelDelta{Kind: pi.DeltaTool, Index: i, CallID: c.ID, Name: c.Name, Text: string(c.Arguments)})
				}
				if result.Usage != nil {
					u := *result.Usage
					emit(pi.ModelDelta{Kind: pi.DeltaUsage, Usage: &u})
				}
			}
		}
		closeError := resp.Body.Close()
		if e != nil {
			return pi.Message{}, e
		}
		if closeError != nil {
			return pi.Message{}, closeError
		}
		return result, nil
	}
	return pi.Message{}, errors.New("retry attempts exhausted")
}
func retryAfter(value string) time.Duration {
	if seconds, e := strconv.Atoi(value); e == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	if date, e := http.ParseTime(value); e == nil {
		delay := time.Until(date)
		if delay > 0 {
			return delay
		}
	}
	return 0
}
