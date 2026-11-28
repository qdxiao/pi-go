package recovery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/adapters/gormstore"
	"gorm.io/gorm/logger"
)

var scope = pi.Scope{TenantID: "process-recovery"}

type model struct{}

func (model) Generate(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
	if len(r.Messages) > 0 && r.Messages[len(r.Messages)-1].Role == pi.RoleTool {
		return pi.Message{Role: pi.RoleAssistant, Content: "done"}, nil
	}
	return pi.Message{Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "stable-call", Name: "remote", Arguments: json.RawMessage(`{}`)}}}, nil
}

type remoteExecutor struct {
	url   string
	crash bool
}

func (e remoteExecutor) Execute(ctx context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.url, nil)
	if err != nil {
		return pi.ToolResult{}, err
	}
	req.Header.Set("Idempotency-Key", tc.Call.ID)
	req.Header.Set("X-Fence", fmt.Sprint(tc.Fence))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return pi.ToolResult{}, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return pi.ToolResult{}, err
	}
	if e.crash {
		os.Exit(0)
	} // remote effect committed; no result saved; no defers.
	return pi.ToolResult{Content: string(data)}, nil
}
func open(t *testing.T, driver, dsn string) *gormstore.Store {
	t.Helper()
	s, err := gormstore.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	s.DB().Logger = logger.Default.LogMode(logger.Silent)
	if err = s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	db, _ := s.DB().DB()
	t.Cleanup(func() { _ = db.Close() })
	return s
}

func TestRecoveryHelper(t *testing.T) {
	mode := os.Getenv("PI_GO_RECOVERY_HELPER")
	if mode == "" {
		t.Skip("child-process helper")
	}
	s := open(t, os.Getenv("PI_GO_RECOVERY_DRIVER"), os.Getenv("PI_GO_RECOVERY_DSN"))
	r, err := pi.New(pi.Config{Model: model{}, Store: s, Executor: remoteExecutor{url: os.Getenv("PI_GO_RECOVERY_URL"), crash: mode == "crash"}, Recovery: pi.Retry})
	if err != nil {
		t.Fatal(err)
	}
	if mode == "after_result" {
		r, err = pi.New(pi.Config{Model: model{}, Store: s, Executor: remoteExecutor{url: os.Getenv("PI_GO_RECOVERY_URL")}, DurableEvents: exitSink{}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if mode == "before_tool" {
		r, err = pi.New(pi.Config{Model: model{}, Store: s, Executor: remoteExecutor{url: os.Getenv("PI_GO_RECOVERY_URL")}, Hooks: pi.Hooks{BeforeTool: func(context.Context, pi.ToolContext) error { os.Exit(0); return nil }}})
		if err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if mode == "crash" || mode == "after_result" || mode == "before_tool" {
		if e := s.CreateSession(ctx, pi.NewSession(scope, "session")); e != nil {
			t.Fatal(e)
		}
	}
	if mode == "crash" || mode == "after_result" || mode == "before_tool" {
		_, err = r.Run(ctx, pi.Request{ID: "run", Scope: scope, SessionID: "session", Messages: []pi.Message{{Role: pi.RoleUser, Content: "start"}}, Tools: []pi.Tool{{Name: "remote", Parameters: json.RawMessage(`{"type":"object"}`)}}})
	} else {
		var snap pi.Snapshot
		snap, err = r.Resume(ctx, scope, "run")
		if err == nil && snap.Status != pi.RunCompleted {
			t.Fatal(snap)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}

func processRecovery(t *testing.T, driver, dsn, crashMode string) {
	var mu sync.Mutex
	attempts, effects := 0, 0
	keys := map[string]bool{}
	var fences []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		id := r.Header.Get("Idempotency-Key")
		attempts++
		fences = append(fences, r.Header.Get("X-Fence"))
		if !keys[id] {
			keys[id] = true
			effects++
		}
		_, _ = w.Write([]byte(`{"created":true}`))
	}))
	defer server.Close()
	if driver == "sqlite" {
		dsn = filepath.Join(t.TempDir(), "crash.db") + "?_busy_timeout=5000&_journal_mode=WAL"
	}
	s := open(t, driver, dsn)
	if driver != "sqlite" {
		for _, table := range []string{"pi_go_runs", "pi_go_sessions"} {
			if e := s.DB().Exec("DELETE FROM " + table).Error; e != nil {
				t.Fatal(e)
			}
		}
	}
	child := func(mode string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRecoveryHelper$", "-test.v")
		cmd.Env = append(os.Environ(), "PI_GO_RECOVERY_HELPER="+mode, "PI_GO_RECOVERY_DRIVER="+driver, "PI_GO_RECOVERY_DSN="+dsn, "PI_GO_RECOVERY_URL="+server.URL)
		if output, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("child %s: %v\n%s", mode, e, output)
		}
	}
	child(crashMode) // Wait establishes that the former worker is actually dead.
	snap, err := s.Load(context.Background(), scope, "run")
	expectedStatus := pi.ToolRunning
	if crashMode == "after_result" {
		expectedStatus = pi.ToolDone
	}
	if crashMode == "before_tool" {
		expectedStatus = pi.ToolPending
	}
	if err != nil || len(snap.Calls) != 1 || snap.Calls[0].Status != expectedStatus {
		t.Fatalf("%+v %v", snap, err)
	}
	old, err := s.InspectLease(context.Background(), scope, "run")
	if err != nil || old.Token == "" {
		t.Fatalf("%+v %v", old, err)
	}
	if _, err = s.Acquire(context.Background(), scope, "run"); !errors.Is(err, pi.ErrBusy) {
		t.Fatal(err)
	}
	if err = s.RevokeLease(context.Background(), scope, "run", old); err != nil {
		t.Fatal(err)
	}
	// Default recovery must not repeat an unknown remote effect.
	if crashMode == "crash" {
		r, _ := pi.New(pi.Config{Model: model{}, Store: s, Executor: remoteExecutor{url: server.URL}})
		if _, err = r.Resume(context.Background(), scope, "run"); !errors.Is(err, pi.ErrSuspended) {
			t.Fatal(err)
		}
	}
	child("resume")
	snap, err = s.Load(context.Background(), scope, "run")
	if err != nil || snap.Status != pi.RunCompleted || len(snap.Messages) != 4 {
		t.Fatalf("%+v %v", snap, err)
	}
	if err = s.Save(context.Background(), snap, snap.Revision, old.Token); !errors.Is(err, pi.ErrBusy) {
		t.Fatal("revoked writer was not fenced", err)
	}
	session, e := s.LoadSession(context.Background(), scope, "session")
	if e != nil {
		t.Fatal(e)
	}
	history, e := pi.SessionHistory(session, session.Branches["main"].Head)
	if e != nil || len(history) != 4 || session.Branches["main"].ActiveRun != "" {
		t.Fatalf("session not recovered atomically: %+v %v", session, e)
	}
	mu.Lock()
	defer mu.Unlock()
	expectedAttempts := 1
	if crashMode == "crash" {
		expectedAttempts = 2
	}
	if attempts != expectedAttempts || effects != 1 || len(keys) != 1 || len(fences) != expectedAttempts || expectedAttempts == 2 && fences[0] == fences[1] {
		t.Fatalf("attempts=%d effects=%d keys=%v fences=%v", attempts, effects, keys, fences)
	}
}

type exitSink struct{}

func (exitSink) Deliver(_ context.Context, event pi.DurableEvent) error {
	if event.Type == pi.EventToolEnd {
		os.Exit(0)
	}
	return nil
}

// External DSNs must identify dedicated disposable databases. These tests clear
// pi_go_runs/pi_go_sessions, just like the shared SQL contract harness.
func TestProcessDeathRemoteEffectAndResume(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			dsn := ""
			if driver == "postgres" {
				dsn = os.Getenv("PI_GO_POSTGRES_DSN")
			}
			if driver == "mysql" {
				dsn = os.Getenv("PI_GO_MYSQL_DSN")
			}
			if driver != "sqlite" && dsn == "" {
				t.Skip("external dedicated SQL not configured")
			}
			for _, phase := range []string{"before_tool", "crash", "after_result"} {
				t.Run(phase, func(t *testing.T) { processRecovery(t, driver, dsn, phase) })
			}
		})
	}
}
