package chatcompletions_test

import (
	"context"
	"os"
	"testing"
	"time"

	pi "github.com/qdxiao/pi-go"
	chat "github.com/qdxiao/pi-go/adapters/chatcompletions"
	"github.com/qdxiao/pi-go/memory"
	am "github.com/qdxiao/pi-go/tests/activitymonitor"
)

// TestDeepSeekLive is opt-in: it sends synthetic messages to the configured
// external endpoint and incurs provider usage. It is never a scripted model.
func TestDeepSeekLive(t *testing.T) {
	if os.Getenv("DEEPSEEK_LIVE") != "1" {
		t.Skip("set DEEPSEEK_LIVE=1 and DeepSeek credentials to run real semantic validation")
	}
	model, err := chat.NewDeepSeek(chat.Options{BaseURL: os.Getenv("DEEPSEEK_BASE_URL"), APIKey: os.Getenv("DEEPSEEK_API_KEY"), Model: os.Getenv("DEEPSEEK_MODEL"), Streaming: true})
	if err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	store := am.NewMemoryStore()
	monitor, err := am.New(am.Config{Model: model, Runs: memory.New(), Store: store, Location: zone})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	message := func(id, text, stamp string) am.ChatMessage {
		ts, e := time.Parse(time.RFC3339, stamp)
		if e != nil {
			t.Fatal(e)
		}
		return am.ChatMessage{ID: id, SenderID: "bd1", IsBD: true, Time: ts, Text: text}
	}
	scope := pi.Scope{TenantID: "synthetic-live"}
	partial, err := monitor.Ingest(ctx, scope, "g", []am.ChatMessage{message("a", "洗衣液满100返20", "2026-10-30T15:00:00+08:00")})
	if err != nil {
		t.Fatal(err)
	}
	if len(partial.Activities) != 1 || len(partial.Activities[0].Tiers) != 1 || partial.Activities[0].Tiers[0].MinSpend.Value != "100" || partial.Activities[0].Tiers[0].Rebate.Value != "20" || partial.Activities[0].PublishTime.Value != "" || partial.Activities[0].Quota.Value != "" || partial.Activities[0].Requirement.Value != "" {
		t.Fatalf("partial extraction mismatch: %+v", partial)
	}
	complete, err := monitor.Ingest(ctx, scope, "g", []am.ChatMessage{message("b", "今晚8点发，30个名额，需要客户提交图文", "2026-10-30T15:00:02+08:00")})
	if err != nil {
		t.Fatal(err)
	}
	if len(complete.Activities) != 1 || complete.Activities[0].AnchorID != "a" || complete.Activities[0].Quota.Value != "30" || complete.Activities[0].Requirement.Value != "image_text" || complete.Activities[0].PublishTime.Value == "" {
		t.Fatalf("multi-message extraction mismatch: %+v", complete)
	}
	today, err := monitor.Ingest(ctx, scope, "g", []am.ChatMessage{message("c", "今天洗衣液跟昨天一样，名额改40个，晚上9点发", "2026-10-31T15:00:00+08:00")})
	if err != nil {
		t.Fatal(err)
	}
	var current *am.Activity
	for i := range today.Activities {
		if today.Activities[i].AnchorID == "c" {
			current = &today.Activities[i]
		}
	}
	if current == nil || len(current.Tiers) != 1 || current.Tiers[0].Rebate.Value != "20" || current.Tiers[0].Rebate.FromActivity != complete.Activities[0].ID || current.Quota.Value != "40" || current.Requirement.Value != "image_text" {
		t.Fatalf("historical extraction mismatch: %+v", today)
	}
}
