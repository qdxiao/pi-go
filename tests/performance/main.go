// Command performance measures deterministic SDK overhead, never LLM/API capacity.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type model struct{ max atomic.Int64 }

func (m *model) Generate(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
	n := int64(len(r.Messages))
	for n > m.max.Load() {
		old := m.max.Load()
		m.max.CompareAndSwap(old, n)
	}
	return pi.Message{Role: pi.RoleAssistant, Content: "deterministic response"}, nil
}

type result struct {
	Name                                                                   string
	Runs, Concurrency                                                      int
	DurationSeconds, OperationsPerSecond, P50Milliseconds, P95Milliseconds float64
	AllocatedBytes, PeakHeapBytes                                          uint64
	MaxModelMessages                                                       int64
}
type report struct {
	Date, GoVersion, OS, Architecture string
	CPUs                              int
	Results                           []result
	Scope                             string
}

func measure(name string, runs, concurrency int, operation func(int) error, m *model) result {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	peak.Store(before.HeapAlloc)
	stop := make(chan struct{})
	sampleDone := make(chan struct{})
	go func() {
		defer close(sampleDone)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				var sample runtime.MemStats
				runtime.ReadMemStats(&sample)
				n := sample.HeapAlloc
				for n > peak.Load() {
					old := peak.Load()
					peak.CompareAndSwap(old, n)
				}
			}
		}
	}()
	var next atomic.Int64
	latencies := make([]time.Duration, runs)
	var wait sync.WaitGroup
	started := time.Now()
	for worker := 0; worker < concurrency; worker++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= runs {
					return
				}
				t := time.Now()
				if e := operation(i); e != nil {
					panic(e)
				}
				latencies[i] = time.Since(t)
			}
		}()
	}
	wait.Wait()
	elapsed := time.Since(started)
	close(stop)
	<-sampleDone
	runtime.ReadMemStats(&after)
	if after.HeapAlloc > peak.Load() {
		peak.Store(after.HeapAlloc)
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	return result{Name: name, Runs: runs, Concurrency: concurrency, DurationSeconds: elapsed.Seconds(), OperationsPerSecond: float64(runs) / elapsed.Seconds(), P50Milliseconds: float64(latencies[runs/2]) / 1e6, P95Milliseconds: float64(latencies[min(runs-1, int(float64(runs)*.95))]) / 1e6, AllocatedBytes: after.TotalAlloc - before.TotalAlloc, PeakHeapBytes: peak.Load(), MaxModelMessages: m.max.Load()}
}
func main() {
	runs := flag.Int("runs", 400, "independent runs")
	concurrency := flag.Int("concurrency", 32, "host worker concurrency")
	turns := flag.Int("turns", 300, "serial conversation inputs")
	flag.Parse()
	if *runs < 1 || *concurrency < 1 || *turns < 1 {
		panic("positive sizes required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	scope := pi.Scope{TenantID: "benchmark"}
	m := &model{}
	store := memory.New()
	agent, e := pi.New(pi.Config{Model: m, Store: store})
	if e != nil {
		panic(e)
	}
	independent := measure("independent_memory_runs", *runs, *concurrency, func(i int) error {
		_, e := agent.Run(ctx, pi.Request{ID: fmt.Sprintf("run-%d", i), Scope: scope, Messages: []pi.Message{{Role: pi.RoleUser, Content: strings.Repeat("x", 64)}}})
		return e
	}, m)
	m = &model{}
	store = memory.New()
	sessions, _ := pi.NewSessions(store)
	if _, e = sessions.Create(ctx, scope, "long"); e != nil {
		panic(e)
	}
	agent, e = pi.New(pi.Config{Model: m, Store: store, ContextBuilder: pi.DefaultContextBuilder{MaxInputTokens: 4096}})
	if e != nil {
		panic(e)
	}
	long := measure("long_session_with_context_trimming", *turns, 1, func(i int) error {
		_, e := agent.Run(ctx, pi.Request{ID: fmt.Sprintf("turn-%d", i), Scope: scope, SessionID: "long", Messages: []pi.Message{{Role: pi.RoleUser, Content: strings.Repeat("x", 64)}}})
		return e
	}, m)
	value := report{Date: time.Now().UTC().Format(time.RFC3339), GoVersion: runtime.Version(), OS: runtime.GOOS, Architecture: runtime.GOARCH, CPUs: runtime.NumCPU(), Results: []result{independent, long}, Scope: "Synthetic in-memory SDK overhead; no network, real model, SQL latency or production throughput claim. Peak heap sampled every 10ms, whole process; TotalAlloc is workload delta."}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if e = encoder.Encode(value); e != nil {
		panic(e)
	}
}
