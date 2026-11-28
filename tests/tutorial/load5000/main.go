// Command load5000 measures isolated-process SDK load, not real LLM capacity.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/adapters/gormstore"
	"github.com/qdxiao/pi-go/memory"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

type sample struct {
	Seconds                  float64
	HeapMiB                  float64
	Goroutines               int
	ActiveRuns, ActiveModels int64
	CPUPercentOf4            float64
}
type report struct {
	Name, Platform, GoVersion, StartedAt                                  string
	Sessions, GoMaxProcs, InputBytes, ResponseBytes, ToolResultBytes      int
	ModelDelayMS, ToolDelayMS                                             int
	MemoryTargetGiB                                                       int
	HardCPULimit, HardMemoryLimit                                         bool
	TerminalCompleted, WorkerLimit                                        int
	Completed, Failed                                                     int
	ErrorCounts                                                           map[string]int
	DurationSeconds, RunsPerSecond, P50MS, P95MS, P99MS, MaxMS            float64
	CPUSeconds, AverageCores, CPUPercentOf4                               float64
	MaxRSSMiB, PeakHeapMiB, EndHeapMiB, TotalAllocatedMiB, TotalGCPauseMS float64
	GCCycles                                                              uint32
	PeakActiveRuns, PeakModelCalls                                        int64
	ModelCalls, ToolCalls                                                 int64
	RetainedAfterGCMiB, DatabaseMiB                                       float64
	Samples                                                               []sample
}

func rss(r syscall.Rusage) float64 {
	n := float64(r.Maxrss)
	if runtime.GOOS == "linux" {
		n *= 1024
	}
	return n / (1 << 20)
}
func usage() (float64, syscall.Rusage) {
	var r syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &r)
	return float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6, r
}
func peak(dst *atomic.Int64, n int64) {
	for n > dst.Load() {
		old := dst.Load()
		if dst.CompareAndSwap(old, n) {
			return
		}
	}
}
func delay(ctx context.Context, d time.Duration) error {
	if d == 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
func main() { os.Exit(run()) }
func run() int {
	workers := flag.Int("workers", 0, "admitted concurrent Runs; 0 means all")
	n := flag.Int("sessions", 5000, "simultaneous distinct sessions")
	storeKind := flag.String("store", "memory", "memory or sqlite")
	tool := flag.Bool("tool", true, "two model calls plus one tool")
	modelMS := flag.Int("model-ms", 1000, "delay per model call")
	toolMS := flag.Int("tool-ms", 100, "tool delay")
	out := flag.String("out", "result.json", "report path")
	work := flag.String("work", "", "scratch directory")
	flag.Parse()
	if *n < 1 || *modelMS < 0 || *toolMS < 0 {
		panic("invalid flags")
	}
	runtime.GOMAXPROCS(4)
	debug.SetMemoryLimit(6 << 30)
	tmp, e := os.MkdirTemp(*work, "pi-go-load-")
	must(e)
	defer os.RemoveAll(tmp)
	var store pi.SessionStore
	closeStore := func() {}
	switch *storeKind {
	case "memory":
		store = memory.New()
	case "sqlite":
		s, e := gormstore.Open("sqlite", filepath.Join(tmp, "load.db")+"?_busy_timeout=10000&_journal_mode=WAL")
		must(e)
		must(s.Migrate(context.Background()))
		store = s
		db, e := s.DB().DB()
		must(e)
		closeStore = func() { _ = db.Close() }
	default:
		panic("unknown store")
	}
	defer closeStore()
	var active, models, peakActive, peakModels, modelCalls, toolCalls, terminals atomic.Int64
	var semaphore chan struct{}
	if *workers > 0 {
		semaphore = make(chan struct{}, *workers)
	}
	model := pi.ModelFunc(func(ctx context.Context, req pi.ModelRequest, _ func(string)) (pi.Message, error) {
		modelCalls.Add(1)
		now := models.Add(1)
		peak(&peakModels, now)
		defer models.Add(-1)
		if e := delay(ctx, time.Duration(*modelMS)*time.Millisecond); e != nil {
			return pi.Message{}, e
		}
		if *tool && req.Messages[len(req.Messages)-1].Role != pi.RoleTool {
			return pi.Message{Version: pi.CurrentMessageVersion, Role: pi.RoleAssistant, ToolCalls: []pi.ToolCall{{ID: "lookup", Name: "lookup", Arguments: json.RawMessage(`{"id":"item"}`)}}, Usage: &pi.Usage{InputTokens: 512, OutputTokens: 32}}, nil
		}
		return pi.Message{Version: pi.CurrentMessageVersion, Role: pi.RoleAssistant, Content: strings.Repeat("r", 1024), Usage: &pi.Usage{InputTokens: 512, OutputTokens: 256}}, nil
	})
	cfg := pi.Config{Model: model, Store: store}
	if *tool {
		cfg.Executor = pi.ToolExecutorFunc(func(ctx context.Context, tc pi.ToolContext) (pi.ToolResult, error) {
			toolCalls.Add(1)
			if e := delay(ctx, time.Duration(*toolMS)*time.Millisecond); e != nil {
				return pi.ToolResult{}, e
			}
			return pi.ToolResult{Content: strings.Repeat("t", 512)}, nil
		})
	}
	agent, e := pi.New(cfg)
	must(e)
	sessions, e := pi.NewSessions(store)
	must(e)
	scope := pi.Scope{TenantID: "load-test", ProjectID: "performance"}
	// Prepare containers before timing. All 5000 tasks start from one barrier.
	for i := 0; i < *n; i++ {
		_, e = sessions.Create(context.Background(), scope, fmt.Sprint("session-", i))
		must(e)
	}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	durations := make([]float64, *n)
	errs := make([]error, *n)
	startGate := make(chan struct{})
	var ready, done sync.WaitGroup
	ready.Add(*n)
	done.Add(*n)
	var started time.Time
	for i := 0; i < *n; i++ {
		go func(i int) {
			defer done.Done()
			ready.Done()
			<-startGate
			begin := time.Now()
			if semaphore != nil {
				semaphore <- struct{}{}
				defer func() { <-semaphore }()
			}
			peak(&peakActive, active.Add(1))
			defer active.Add(-1)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			req := pi.Request{ID: fmt.Sprint("run-", i), SessionID: fmt.Sprint("session-", i), Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: strings.Repeat("x", 2048)}}, MaxTurns: 4}
			if *tool {
				req.Tools = []pi.Tool{{Name: "lookup", Version: "1", Parameters: json.RawMessage(`{"type":"object"}`)}}
			}
			s, e := agent.Run(ctx, req)
			if s.Status == pi.RunCompleted {
				terminals.Add(1)
			}
			if e == nil && s.Status != pi.RunCompleted {
				e = fmt.Errorf("status=%s", s.Status)
			}
			errs[i] = e
			durations[i] = float64(time.Since(begin).Microseconds()) / 1000
		}(i)
	}
	ready.Wait()
	cpu0, _ := usage()
	started = time.Now()
	var samples []sample
	var peakHeap uint64
	stop := make(chan struct{})
	sampleDone := make(chan struct{})
	go func() {
		defer close(sampleDone)
		timer := time.NewTicker(100 * time.Millisecond)
		defer timer.Stop()
		lastCPU, lastTime := cpu0, started
		for {
			select {
			case <-stop:
				return
			case now := <-timer.C:
				var m runtime.MemStats
				runtime.ReadMemStats(&m)
				if m.HeapAlloc > peakHeap {
					peakHeap = m.HeapAlloc
				}
				cpu, _ := usage()
				samples = append(samples, sample{Seconds: now.Sub(started).Seconds(), HeapMiB: float64(m.HeapAlloc) / (1 << 20), Goroutines: runtime.NumGoroutine(), ActiveRuns: active.Load(), ActiveModels: models.Load(), CPUPercentOf4: (cpu - lastCPU) / now.Sub(lastTime).Seconds() / 4 * 100})
				lastCPU, lastTime = cpu, now
			}
		}
	}()
	close(startGate)
	done.Wait()
	elapsed := time.Since(started).Seconds()
	cpu1, ru := usage()
	close(stop)
	<-sampleDone
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > peakHeap {
		peakHeap = after.HeapAlloc
	}
	r := report{Name: fmt.Sprintf("%s-tool%v-model%dms", *storeKind, *tool, *modelMS), Platform: runtime.GOOS + "/" + runtime.GOARCH, GoVersion: runtime.Version(), StartedAt: started.UTC().Format(time.RFC3339), Sessions: *n, GoMaxProcs: 4, InputBytes: 2048, ResponseBytes: 1024, ToolResultBytes: 512, ModelDelayMS: *modelMS, ToolDelayMS: *toolMS, MemoryTargetGiB: 6, DurationSeconds: elapsed, RunsPerSecond: float64(*n) / elapsed, CPUSeconds: cpu1 - cpu0, AverageCores: (cpu1 - cpu0) / elapsed, CPUPercentOf4: (cpu1 - cpu0) / elapsed / 4 * 100, MaxRSSMiB: rss(ru), PeakHeapMiB: float64(peakHeap) / (1 << 20), EndHeapMiB: float64(after.HeapAlloc) / (1 << 20), TotalAllocatedMiB: float64(after.TotalAlloc-before.TotalAlloc) / (1 << 20), GCCycles: after.NumGC - before.NumGC, TotalGCPauseMS: float64(after.PauseTotalNs-before.PauseTotalNs) / 1e6, PeakActiveRuns: peakActive.Load(), PeakModelCalls: peakModels.Load(), ModelCalls: modelCalls.Load(), ToolCalls: toolCalls.Load(), Samples: samples, ErrorCounts: map[string]int{}}
	r.TerminalCompleted = int(terminals.Load())
	r.WorkerLimit = *workers
	for _, e := range errs {
		if e == nil {
			r.Completed++
		} else {
			r.Failed++
			r.ErrorCounts[e.Error()]++
		}
	}
	r.RunsPerSecond = float64(r.Completed) / elapsed
	sort.Float64s(durations)
	r.P50MS = durations[int(float64(*n-1)*.50)]
	r.P95MS = durations[int(float64(*n-1)*.95)]
	r.P99MS = durations[int(float64(*n-1)*.99)]
	r.MaxMS = durations[*n-1]
	runtime.GC()
	runtime.KeepAlive(store)
	var retained runtime.MemStats
	runtime.ReadMemStats(&retained)
	r.RetainedAfterGCMiB = float64(retained.HeapAlloc) / (1 << 20)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if stat, e := os.Stat(filepath.Join(tmp, "load.db") + suffix); e == nil {
			r.DatabaseMiB += float64(stat.Size()) / (1 << 20)
		}
	}
	data, e := json.MarshalIndent(r, "", "  ")
	must(e)
	must(os.WriteFile(*out, data, 0600))
	fmt.Printf("%s: %d/%d OK %.2fs %.1f runs/s p95 %.0fms RSS %.1fMiB CPU %.1f%% of4\n", r.Name, r.Completed, *n, r.DurationSeconds, r.RunsPerSecond, r.P95MS, r.MaxRSSMiB, r.CPUPercentOf4)
	if r.Failed > 0 {
		return 1
	}
	return 0
}
func must(e error) {
	if e != nil {
		panic(e)
	}
}
