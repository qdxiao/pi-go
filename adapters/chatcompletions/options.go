// Package chatcompletions implements a configurable Chat Completions protocol
// adapter. It owns no state, local tools or credentials in SDK snapshots.
package chatcompletions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	pi "github.com/qdxiao/pi-go"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"
)

type Media struct{ URL, FileID, FileData, Filename string }
type MediaResolver interface {
	Resolve(context.Context, pi.Scope, pi.Artifact) (Media, error)
}
type Options struct {
	Provider, Model, Revision, BaseURL, APIKey         string
	Credentials                                        func(context.Context, pi.Scope) (string, error)
	Client                                             *http.Client
	Capabilities                                       pi.ModelCapabilities
	Streaming, IncludeUsage, AllowHTTP                 bool
	MaxOutputTokens, MaxResponseBytes, MaxRequestBytes int
	MaxAttempts                                        int
	RetryDelay                                         time.Duration
	Extra                                              map[string]json.RawMessage
	Media                                              MediaResolver
}
type Model struct {
	opts     Options
	endpoint string
	client   *http.Client
}

func New(options Options) (*Model, error) {
	if options.Media != nil {
		v := reflect.ValueOf(options.Media)
		switch v.Kind() {
		case reflect.Pointer, reflect.Func, reflect.Map, reflect.Interface, reflect.Slice:
			if v.IsNil() {
				options.Media = nil
			}
		}
	}
	if options.Provider == "" || options.Model == "" || (options.APIKey == "" && options.Credentials == nil) {
		return nil, pi.ErrInvalidInput
	}
	u, e := url.Parse(options.BaseURL)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(options.AllowHTTP && u.Scheme == "http")) {
		return nil, pi.ErrInvalidInput
	}
	if options.Streaming && !options.Capabilities.Streaming {
		return nil, pi.ErrUnsupported
	}
	if options.MaxOutputTokens == 0 {
		options.MaxOutputTokens = 4096
	}
	if options.MaxResponseBytes == 0 {
		options.MaxResponseBytes = 8 << 20
	}
	if options.MaxRequestBytes == 0 {
		options.MaxRequestBytes = 32 << 20
	}
	if options.MaxAttempts == 0 {
		options.MaxAttempts = 1
	}
	if options.RetryDelay == 0 {
		options.RetryDelay = 100 * time.Millisecond
	}
	if options.MaxOutputTokens < 1 || options.MaxResponseBytes < 1 || options.MaxResponseBytes > 64<<20 || options.MaxRequestBytes < 1 || options.MaxAttempts < 1 || options.MaxAttempts > 8 || options.RetryDelay < 0 || options.RetryDelay > time.Minute {
		return nil, pi.ErrInvalidInput
	}
	if max := options.Capabilities.MaxOutputTokens; max > 0 && options.MaxOutputTokens > max {
		return nil, pi.ErrInvalidInput
	}
	client := options.Client
	if client == nil {
		client = &http.Client{Timeout: 90 * time.Second}
	}
	copy := *client
	if copy.CheckRedirect == nil {
		copy.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	}
	extra := map[string]json.RawMessage{}
	for key, v := range options.Extra {
		switch key {
		case "model", "messages", "tools", "stream", "stream_options", "max_tokens", "n":
			return nil, pi.ErrInvalidInput
		}
		if !json.Valid(v) {
			return nil, pi.ErrInvalidInput
		}
		extra[key] = append(json.RawMessage(nil), v...)
	}
	options.Extra = extra
	return &Model{opts: options, endpoint: strings.TrimRight(options.BaseURL, "/") + "/chat/completions", client: &copy}, nil
}
func NewDeepSeek(options Options) (*Model, error) {
	options.Provider = "deepseek"
	if options.BaseURL == "" {
		options.BaseURL = "https://api.deepseek.com"
	}
	options.Capabilities.Tools = true
	options.Capabilities.Streaming = true
	options.Capabilities.Usage = true
	options.Capabilities.Reasoning = true
	if options.Extra == nil {
		options.Extra = map[string]json.RawMessage{}
	}
	// Copy before adding provider defaults; never mutate a host-owned map.
	extra := map[string]json.RawMessage{}
	for k, v := range options.Extra {
		extra[k] = v
	}
	options.Extra = extra
	if _, ok := options.Extra["thinking"]; !ok {
		options.Extra["thinking"] = json.RawMessage(`{"type":"disabled"}`)
	}
	if options.Streaming {
		options.IncludeUsage = true
	}
	return New(options)
}
func NewMistral(options Options) (*Model, error) {
	if options.Capabilities.Files {
		return nil, fmt.Errorf("%w: Mistral document parts require a separate mapping", pi.ErrUnsupported)
	}
	options.Provider = "mistral"
	if options.BaseURL == "" {
		options.BaseURL = "https://api.mistral.ai/v1"
	}
	options.Capabilities.Tools = true
	options.Capabilities.Streaming = true
	options.Capabilities.Usage = true
	return New(options)
}
func (m *Model) Info() pi.ModelInfo {
	return pi.ModelInfo{Provider: m.opts.Provider, ModelID: m.opts.Model, Revision: m.opts.Revision, Capabilities: m.opts.Capabilities}
}

type APIError struct {
	Status     int
	RequestID  string
	RetryAfter time.Duration
}

func (e *APIError) Error() string {
	return fmt.Sprintf("provider HTTP %d (%s; response omitted)", e.Status, http.StatusText(e.Status))
}
func (e *APIError) Retryable() bool {
	return e.Status == 429 || e.Status == 502 || e.Status == 503 || e.Status == 504
}

var ErrTruncated = errors.New("incomplete provider generation")
var ErrResponseSize = errors.New("provider response exceeds limit")
var _ pi.Model = (*Model)(nil)
var _ pi.DetailedModel = (*Model)(nil)
var _ pi.ModelDescriber = (*Model)(nil)
