package activitymonitor

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

var money = regexp.MustCompile(`^(0|[1-9][0-9]*)(\.[0-9]{1,2})?$`)
var quota = regexp.MustCompile(`^[1-9][0-9]*$`)
var requirements = map[string]bool{"image_text": true, "image_only": true, "text_only": true, "positive_review_only": true}

// Validate checks structural provenance, not natural-language truth. Semantic
// accuracy must be measured separately with a labelled, real-message dataset.
func Validate(a *Analysis, v View, loc *time.Location) error {
	if loc == nil {
		return errors.New("timezone required")
	}
	if a.Activities == nil || a.Questions == nil {
		return errors.New("activities and questions arrays required")
	}
	messages := map[string]ChatMessage{}
	for _, m := range v.Messages {
		messages[m.ID] = m
	}
	old := map[string]Activity{}
	for _, x := range v.Activities {
		old[x.ID] = x
	}
	anchors := map[string]bool{}
	for i := range a.Activities {
		x := &a.Activities[i]
		anchor, ok := messages[x.AnchorID]
		if !ok || !anchor.IsBD || anchors[x.AnchorID] {
			return errors.New("anchor must be a unique BD message in context")
		}
		anchors[x.AnchorID] = true
		h := sha256.Sum256([]byte(x.AnchorID))
		x.ID = "activity-" + hex.EncodeToString(h[:12])
		x.Date = anchor.Time.In(loc).Format("2006-01-02")
		x.BDID = anchor.SenderID
		x.Missing = nil
		x.Status = "needs_review"
		fields := map[string]*Field{"publish_time": &x.PublishTime, "quota": &x.Quota, "requirement": &x.Requirement}
		if len(x.Tiers) == 0 {
			x.Missing = append(x.Missing, "tiers")
		}
		for j := range x.Tiers {
			fields[fmt.Sprintf("tiers.%d.min_spend", j)] = &x.Tiers[j].MinSpend
			fields[fmt.Sprintf("tiers.%d.rebate", j)] = &x.Tiers[j].Rebate
		}
		for name, f := range fields {
			if f.Value == "" {
				if f.FromActivity != "" || f.GlossaryTerm != "" || len(f.Evidence) > 0 {
					return fmt.Errorf("unknown %s must not claim provenance", name)
				}
				x.Missing = append(x.Missing, name)
				continue
			}
			if len(f.Evidence) == 0 {
				return fmt.Errorf("%s requires evidence", name)
			}
			bdEvidence := false
			for _, e := range f.Evidence {
				m, ok := messages[e.MessageID]
				if !ok || e.Quote == "" || (!strings.Contains(m.Text, e.Quote) && !strings.Contains(m.ImageText, e.Quote)) {
					return fmt.Errorf("%s has fabricated evidence", name)
				}
				if m.IsBD {
					if m.SenderID != anchor.SenderID {
						return fmt.Errorf("%s mixes BD senders", name)
					}
					if m.Time.In(loc).Format("2006-01-02") != x.Date {
						return fmt.Errorf("%s needs same-day evidence or explicit historical inheritance", name)
					}
					bdEvidence = true
				}
			}
			if !bdEvidence {
				return fmt.Errorf("%s has no BD evidence", name)
			}
			if f.GlossaryTerm != "" {
				if v.Glossary[f.GlossaryTerm] != f.Value {
					return fmt.Errorf("unregistered glossary meaning: %s", f.GlossaryTerm)
				}
				found := false
				for _, e := range f.Evidence {
					if strings.Contains(e.Quote, f.GlossaryTerm) {
						found = true
					}
				}
				if !found {
					return errors.New("glossary term absent from evidence")
				}
			}
			if f.FromActivity != "" {
				previous, ok := old[f.FromActivity]
				if !ok {
					return errors.New("unknown historical activity")
				}
				// Matching history must be unambiguous within this group's view.
				yesterday := anchor.Time.In(loc).AddDate(0, 0, -1).Format("2006-01-02")
				count := 0
				for _, candidate := range v.Activities {
					if candidate.BDID == anchor.SenderID && candidate.Date == yesterday {
						count++
					}
				}
				if previous.BDID != anchor.SenderID || previous.Date != yesterday || count != 1 {
					return errors.New("yesterday reference is missing or ambiguous")
				}
				if historicalField(previous, name) != f.Value {
					return fmt.Errorf("inherited %s does not match historical value", name)
				}
			}
			if strings.HasPrefix(name, "tiers.") && !money.MatchString(f.Value) {
				return fmt.Errorf("invalid decimal amount: %s", name)
			}
			if name == "quota" && !quota.MatchString(f.Value) {
				return errors.New("quota must be positive integer")
			}
			if name == "requirement" && !requirements[f.Value] {
				return errors.New("invalid customer requirement")
			}
		}
		sort.Strings(x.Missing)
		if len(x.Missing) == 0 && len(x.Questions) == 0 {
			x.Status = "ready_for_review"
		}
	}
	return nil
}
func historicalField(a Activity, name string) string {
	switch name {
	case "publish_time":
		return a.PublishTime.Value
	case "quota":
		return a.Quota.Value
	case "requirement":
		return a.Requirement.Value
	}
	for i, t := range a.Tiers {
		if name == fmt.Sprintf("tiers.%d.min_spend", i) {
			return t.MinSpend.Value
		}
		if name == fmt.Sprintf("tiers.%d.rebate", i) {
			return t.Rebate.Value
		}
	}
	return ""
}
