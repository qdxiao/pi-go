// Package activitymonitor is a business verification app built on pi-go.
// It is intentionally outside the orchestration SDK core.
package activitymonitor

import (
	"context"
	"time"

	pi "github.com/qdxiao/pi-go"
)

// ChatMessage is supplied by the chat connector. ImageText must come from an
// upstream OCR/vision adapter; the presence of an image says nothing about the
// activity's customer submission requirements.
type ChatMessage struct {
	ID        string    `json:"id"`
	SenderID  string    `json:"sender_id"`
	IsBD      bool      `json:"is_bd"`
	Time      time.Time `json:"time"`
	Text      string    `json:"text"`
	ImageText string    `json:"image_text,omitempty"`
	HasImage  bool      `json:"has_image,omitempty"`
}
type Evidence struct {
	MessageID string `json:"message_id"`
	Quote     string `json:"quote"`
}

// Empty Value means unknown. Historical values require an explicit source
// activity and a current message referring to that activity.
type Field struct {
	Value        string     `json:"value"`
	Evidence     []Evidence `json:"evidence"`
	FromActivity string     `json:"from_activity,omitempty"`
	GlossaryTerm string     `json:"glossary_term,omitempty"`
}
type Tier struct {
	MinSpend Field `json:"min_spend"`
	Rebate   Field `json:"rebate"`
}
type Activity struct {
	// AnchorID is a BD message introducing this activity, not each continuation.
	AnchorID    string   `json:"anchor_id"`
	Tiers       []Tier   `json:"tiers"`
	PublishTime Field    `json:"publish_time"`
	Quota       Field    `json:"quota"`
	Requirement Field    `json:"requirement"`
	Questions   []string `json:"questions"`
	// The application derives these; model values are never trusted.
	ID      string   `json:"id,omitempty"`
	Date    string   `json:"date,omitempty"`
	BDID    string   `json:"bd_id,omitempty"`
	Status  string   `json:"status,omitempty"`
	Missing []string `json:"missing,omitempty"`
}
type Analysis struct {
	Activities []Activity `json:"activities"`
	Questions  []string   `json:"questions"`
}
type View struct {
	Version    uint64            `json:"version"`
	PendingIDs []string          `json:"pending_ids"`
	Messages   []ChatMessage     `json:"messages"`
	Activities []Activity        `json:"activities"`
	Glossary   map[string]string `json:"glossary"`
}

// Store owns business data, independently of pi.StateStore. Append is atomic,
// idempotent by message ID, and rejects changed content for an existing ID.
// Commit upserts activities and stores analysis atomically only if version still
// matches. Both Append and Commit advance Version. All keys include full Scope.
type Store interface {
	Append(context.Context, pi.Scope, string, []ChatMessage) error
	View(context.Context, pi.Scope, string) (View, error)
	Commit(context.Context, pi.Scope, string, uint64, Analysis) error
}
type Config struct {
	Model       pi.Model
	Runs        pi.StateStore
	Store       Store
	Location    *time.Location
	MaxMessages int
}
