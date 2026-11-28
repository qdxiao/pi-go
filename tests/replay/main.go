// replay reads newline-delimited batches from stdin; each line represents one
// host-side debounce flush. It never connects to a chat system itself.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"time"

	pi "github.com/qdxiao/pi-go"
	chat "github.com/qdxiao/pi-go/adapters/chatcompletions"
	"github.com/qdxiao/pi-go/memory"
	"github.com/qdxiao/pi-go/tests/activitymonitor"
)

type batch struct {
	TenantID string                        `json:"tenant_id"`
	GroupID  string                        `json:"group_id"`
	Messages []activitymonitor.ChatMessage `json:"messages"`
	Glossary map[string]string             `json:"glossary,omitempty"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	name := os.Getenv("DEEPSEEK_MODEL")
	if name == "" {
		return fmt.Errorf("set DEEPSEEK_MODEL explicitly")
	}
	model, err := chat.NewDeepSeek(chat.Options{BaseURL: os.Getenv("DEEPSEEK_BASE_URL"), APIKey: os.Getenv("DEEPSEEK_API_KEY"), Model: name, Streaming: os.Getenv("PI_GO_STREAM") == "1"})
	if err != nil {
		return err
	}
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return err
	}
	store := activitymonitor.NewMemoryStore()
	monitor, err := activitymonitor.New(activitymonitor.Config{Model: model, Store: store, Runs: memory.New(), Location: zone})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 64*1024), 2<<20)
	encoder := json.NewEncoder(os.Stdout)
	line := 0
	for scanner.Scan() {
		line++
		var b batch
		if err := json.Unmarshal(scanner.Bytes(), &b); err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
		if b.TenantID == "" || b.GroupID == "" {
			return fmt.Errorf("line %d: tenant_id/group_id required", line)
		}
		scope := pi.Scope{TenantID: b.TenantID}
		if b.Glossary != nil {
			store.SetGlossary(scope, b.GroupID, b.Glossary)
		}
		callCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		analysis, err := monitor.Ingest(callCtx, scope, b.GroupID, b.Messages)
		cancel()
		if err != nil {
			return fmt.Errorf("line %d: %w", line, err)
		}
		if err := encoder.Encode(struct {
			GroupID  string                   `json:"group_id"`
			Analysis activitymonitor.Analysis `json:"analysis"`
		}{b.GroupID, analysis}); err != nil {
			return err
		}
	}
	return scanner.Err()
}
