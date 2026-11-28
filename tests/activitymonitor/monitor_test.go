package activitymonitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type scriptedModel struct {
	analysis Analysis
	seen     []pi.ModelRequest
	fail     error
}

func (m *scriptedModel) Generate(_ context.Context, r pi.ModelRequest, _ func(string)) (pi.Message, error) {
	m.seen = append(m.seen, r)
	if m.fail != nil {
		return pi.Message{}, m.fail
	}
	if r.Messages[len(r.Messages)-1].Role == "tool" {
		if r.Messages[len(r.Messages)-1].IsError {
			return pi.Message{}, errors.New(r.Messages[len(r.Messages)-1].Content)
		}
		return pi.Message{Role: "assistant", Content: "done"}, nil
	}
	b, _ := json.Marshal(m.analysis)
	return pi.Message{Role: "assistant", ToolCalls: []pi.ToolCall{{ID: "submit", Name: "submit_analysis", Arguments: b}}}, nil
}
func loc() *time.Location { return time.FixedZone("Asia/Shanghai", 8*3600) }
func msg(id, text, day string) ChatMessage {
	stamp, _ := time.Parse(time.RFC3339, day+"T10:00:00+08:00")
	return ChatMessage{ID: id, SenderID: "bd-1", IsBD: true, Time: stamp, Text: text}
}
func field(value, id, quote string) Field {
	return Field{Value: value, Evidence: []Evidence{{MessageID: id, Quote: quote}}}
}
func baseActivity() Activity {
	return Activity{AnchorID: "m1", Tiers: []Tier{{MinSpend: field("100", "m1", "满100返20"), Rebate: field("20", "m1", "满100返20")}}, Questions: []string{}}
}
func completeActivity() Activity {
	a := baseActivity()
	a.PublishTime = field("今晚8点", "m2", "今晚8点发，30个名额")
	a.Quota = field("30", "m2", "今晚8点发，30个名额")
	a.Requirement = field("image_text", "m3", "需要客户提交图文")
	return a
}
func monitor(t *testing.T, model pi.Model, store Store, max int) *Monitor {
	t.Helper()
	m, err := New(Config{Model: model, Runs: memory.New(), Store: store, Location: loc(), MaxMessages: max})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestMultiMessageMergeAndCorrection(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{TenantID: "company"}
	store := NewMemoryStore()
	model := &scriptedModel{analysis: Analysis{Activities: []Activity{baseActivity()}, Questions: []string{}}}
	m := monitor(t, model, store, 100)
	first := msg("m1", "满100返20", "2026-10-30")
	a, err := m.Ingest(ctx, scope, "group", []ChatMessage{first})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Activities[0].Missing) != 3 || a.Activities[0].Status != "needs_review" {
		t.Fatalf("%+v", a)
	}
	model.analysis.Activities = []Activity{completeActivity()}
	a, err = m.Ingest(ctx, scope, "group", []ChatMessage{msg("m2", "今晚8点发，30个名额", "2026-10-30"), msg("m3", "需要客户提交图文", "2026-10-30")})
	if err != nil {
		t.Fatal(err)
	}
	if a.Activities[0].Status != "ready_for_review" {
		t.Fatalf("%+v", a)
	}
	corrected := completeActivity()
	corrected.Quota = field("40", "m4", "名额改为40个")
	model.analysis.Activities = []Activity{corrected}
	a, err = m.Ingest(ctx, scope, "group", []ChatMessage{msg("m4", "名额改为40个", "2026-10-30")})
	if err != nil {
		t.Fatal(err)
	}
	v, _ := store.View(ctx, scope, "group")
	if len(v.Activities) != 1 || v.Activities[0].Quota.Value != "40" || len(v.PendingIDs) != 0 {
		t.Fatalf("%+v", v)
	}
	if len(model.seen) < 2 || len(model.seen[0].Tools) != 1 || model.seen[1].Messages[2].Role != "tool" {
		t.Fatal("did not run through pi-go tool loop")
	}
}

func TestYesterdayInheritanceAndOverride(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{}
	store := NewMemoryStore()
	model := &scriptedModel{analysis: Analysis{Activities: []Activity{completeActivity()}, Questions: []string{}}}
	m := monitor(t, model, store, 100)
	a, err := m.Ingest(ctx, scope, "g", []ChatMessage{msg("m1", "满100返20", "2026-10-30"), msg("m2", "今晚8点发，30个名额", "2026-10-30"), msg("m3", "需要客户提交图文", "2026-10-30")})
	if err != nil {
		t.Fatal(err)
	}
	previous := a.Activities[0]
	today := Activity{AnchorID: "m5", Questions: []string{}}
	inherit := func(value string) Field {
		f := field(value, "m5", "今天跟昨天一样")
		f.FromActivity = previous.ID
		return f
	}
	today.Tiers = []Tier{{MinSpend: inherit("100"), Rebate: inherit("20")}}
	today.Requirement = inherit("image_text")
	today.Quota = field("40", "m6", "今天40个名额，晚上9点发")
	today.PublishTime = field("晚上9点", "m6", "今天40个名额，晚上9点发")
	model.analysis.Activities = []Activity{today}
	a, err = m.Ingest(ctx, scope, "g", []ChatMessage{msg("m5", "今天跟昨天一样", "2026-10-31"), msg("m6", "今天40个名额，晚上9点发", "2026-10-31")})
	if err != nil {
		t.Fatal(err)
	}
	if a.Activities[0].Tiers[0].Rebate.FromActivity != previous.ID || a.Activities[0].Quota.Value != "40" {
		t.Fatalf("%+v", a)
	}
	// A guessed inherited amount cannot be saved, even with real quotes.
	today.Tiers[0].Rebate.Value = "99"
	v, _ := store.View(ctx, scope, "g")
	bad := Analysis{Activities: []Activity{today}, Questions: []string{}}
	if err := Validate(&bad, v, loc()); err == nil {
		t.Fatal("accepted invented inherited value")
	}
}

func TestJargonAndFabricatedEvidence(t *testing.T) {
	v := View{Messages: []ChatMessage{msg("m1", "满100返20，晒双", "2026-10-31")}, Glossary: map[string]string{"晒双": "image_text"}}
	a := Analysis{Activities: []Activity{baseActivity()}, Questions: []string{}}
	a.Activities[0].Requirement = field("image_text", "m1", "晒双")
	a.Activities[0].Requirement.GlossaryTerm = "晒双"
	if err := Validate(&a, v, loc()); err != nil {
		t.Fatal(err)
	}
	v.Glossary = nil
	if err := Validate(&a, v, loc()); err == nil {
		t.Fatal("accepted unregistered jargon")
	}
	a.Activities[0].Requirement = field("image_text", "m1", "不存在的原文")
	if err := Validate(&a, v, loc()); err == nil {
		t.Fatal("accepted fabricated quote")
	}
}

func TestModelFailureKeepsMessagesAndRetryIsIdempotent(t *testing.T) {
	ctx := context.Background()
	scope := pi.Scope{}
	store := NewMemoryStore()
	failure := errors.New("provider unavailable")
	model := &scriptedModel{fail: failure}
	m := monitor(t, model, store, 100)
	message := msg("m1", "满100返20", "2026-10-31")
	if _, err := m.Ingest(ctx, scope, "g", []ChatMessage{message}); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	v, _ := store.View(ctx, scope, "g")
	if len(v.Messages) != 1 || len(v.PendingIDs) != 1 {
		t.Fatal(v)
	}
	model.fail = nil
	model.analysis = Analysis{Activities: []Activity{baseActivity()}, Questions: []string{}}
	if _, err := m.Ingest(ctx, scope, "g", []ChatMessage{message}); err != nil {
		t.Fatal(err)
	}
	v, _ = store.View(ctx, scope, "g")
	if len(v.Messages) != 1 || len(v.Activities) != 1 {
		t.Fatal(v)
	}
	message.Text = "changed"
	if err := store.Append(ctx, scope, "g", []ChatMessage{message}); err == nil {
		t.Fatal("accepted changed duplicate")
	}
}

func TestNoActivityAndImageIsNotRequirement(t *testing.T) {
	store := NewMemoryStore()
	model := &scriptedModel{analysis: Analysis{Activities: []Activity{}, Questions: []string{}}}
	m := monitor(t, model, store, 100)
	message := msg("chat", "今天吃什么", "2026-10-31")
	message.IsBD = false
	message.HasImage = true
	a, err := m.Ingest(context.Background(), pi.Scope{}, "g", []ChatMessage{message})
	if err != nil || len(a.Activities) != 0 {
		t.Fatalf("%+v %v", a, err)
	}
	v := View{Messages: []ChatMessage{message}}
	bad := Analysis{Activities: []Activity{{AnchorID: "chat"}}, Questions: []string{}}
	if err := Validate(&bad, v, loc()); err == nil {
		t.Fatal("accepted customer anchor")
	}
}

func TestStaleCommitRejected(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	scope := pi.Scope{}
	_ = store.Append(ctx, scope, "g", []ChatMessage{msg("1", "hi", "2026-10-31")})
	v, _ := store.View(ctx, scope, "g")
	_ = store.Append(ctx, scope, "g", []ChatMessage{msg("2", "new", "2026-10-31")})
	if err := store.Commit(ctx, scope, "g", v.Version, Analysis{}); !errors.Is(err, pi.ErrConflict) {
		t.Fatal(err)
	}
}

func Test400BDGroupIsolation(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	var wg sync.WaitGroup
	for i := 0; i < 400; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			group := fmt.Sprintf("g-%d", i)
			scope := pi.Scope{TenantID: "company"}
			message := msg("same-id", fmt.Sprintf("BD %d", i), "2026-10-31")
			if err := store.Append(ctx, scope, group, []ChatMessage{message}); err != nil {
				t.Error(err)
			}
			v, err := store.View(ctx, scope, group)
			if err != nil || len(v.Messages) != 1 || v.Messages[0].Text != message.Text {
				t.Errorf("group %d isolation failure", i)
			}
		}(i)
	}
	wg.Wait()
	v, _ := store.View(ctx, pi.Scope{TenantID: "other-company"}, "g-1")
	if len(v.Messages) != 0 {
		t.Fatal("tenant leak")
	}
}

func TestBacklogDoesNotSilentlyDropMessages(t *testing.T) {
	store := NewMemoryStore()
	model := &scriptedModel{analysis: Analysis{Activities: []Activity{}, Questions: []string{}}}
	m := monitor(t, model, store, 2)
	_, err := m.Ingest(context.Background(), pi.Scope{}, "g", []ChatMessage{msg("1", "a", "2026-10-31"), msg("2", "b", "2026-10-31"), msg("3", "c", "2026-10-31")})
	if err == nil || !strings.Contains(err.Error(), "backlog") {
		t.Fatal(err)
	}
	if len(model.seen) != 0 {
		t.Fatal("invoked model with lost pending messages")
	}
}

func TestHistoricalReferenceWithoutYesterdayRawMessages(t *testing.T) {
	previous := completeActivity()
	v := View{Messages: []ChatMessage{msg("m1", "满100返20", "2026-10-30"), msg("m2", "今晚8点发，30个名额", "2026-10-30"), msg("m3", "需要客户提交图文", "2026-10-30")}}
	initial := Analysis{Activities: []Activity{previous}, Questions: []string{}}
	if err := Validate(&initial, v, loc()); err != nil {
		t.Fatal(err)
	}
	previous = initial.Activities[0]
	f := field("image_text", "today", "跟昨天一样")
	f.FromActivity = previous.ID
	today := Activity{AnchorID: "today", Requirement: f, Questions: []string{}}
	v = View{Messages: []ChatMessage{msg("today", "跟昨天一样", "2026-10-31")}, Activities: []Activity{previous}}
	analysis := Analysis{Activities: []Activity{today}, Questions: []string{}}
	if err := Validate(&analysis, v, loc()); err != nil {
		t.Fatal(err)
	}
	other := previous
	other.ID = "another"
	v.Activities = append(v.Activities, other)
	if err := Validate(&analysis, v, loc()); err == nil {
		t.Fatal("accepted ambiguous yesterday activities")
	}
}
