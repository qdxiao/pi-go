// Package pi is an embeddable cloud-oriented agent orchestration SDK.
//
// Hosts authenticate Scope, choose Model and StateStore, register tools and own
// transport entrypoints. The core has no shell, local file tool, code execution,
// subprocess, HTTP server or fixed database dependency. Optional adapters live
// in independent modules under adapters/.
//
// Runtime.Run durably creates one input's Run; Resume acquires exclusive store
// ownership and continues it. Invocation cancellation interrupts a recoverable
// Run; Terminate is an explicit durable terminal decision. Unknown remote tool
// outcomes suspend by default; downstream services own business idempotency.
//
// Sessions provide immutable branching history and atomic queued input admission.
// Prepared contexts, resources, usage, approval decisions, budgets and critical
// event journals are persisted with checkpoints. Durable event delivery is at
// least once and consumers deduplicate by ID. Text deltas are provisional.
package pi
