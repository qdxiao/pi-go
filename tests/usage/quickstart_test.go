// This executable example covers the minimal Runtime API in 使用方法.md section 4.
package usage_test

import (
	"context"
	"fmt"
	"log"
	"time"

	pi "github.com/qdxiao/pi-go"
	"github.com/qdxiao/pi-go/memory"
)

type DemoModel struct{}

func (DemoModel) Generate(
	ctx context.Context,
	req pi.ModelRequest,
	emit func(string),
) (pi.Message, error) {
	if err := ctx.Err(); err != nil {
		return pi.Message{}, err
	}
	text := "已收到你的请求。"
	if emit != nil {
		emit(text)
	}
	return pi.Message{Role: "assistant", Content: text}, nil
}

func Example_quickstart() {
	store := memory.New()
	runtime, err := pi.New(pi.Config{
		Model: DemoModel{},
		Store: store,
	})
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	snapshot, err := runtime.Run(ctx, pi.Request{
		ID: "demo-001",
		Scope: pi.Scope{
			TenantID:  "company-001",
			ProjectID: "customer-service",
		},
		Instructions: "你是企业业务助手。",
		Messages: []pi.Message{
			{Role: "user", Content: "你好"},
		},
		MaxTurns: 5,
	})
	if err != nil {
		log.Fatal(err)
	}

	for i := len(snapshot.Messages) - 1; i >= 0; i-- {
		msg := snapshot.Messages[i]
		if msg.Role == "assistant" && len(msg.ToolCalls) == 0 {
			fmt.Println(msg.Content)
			break
		}
	}
	// Output: 已收到你的请求。
}
