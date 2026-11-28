package pi

import (
	"context"
	"errors"
	"time"
)

type RetentionPolicy struct {
	Before time.Time
	After  string
	Limit  int
	DryRun bool
}
type RetentionReport struct {
	Scanned                      int
	Candidates, Deleted, Skipped []string
	Next                         string
}

// RetainRuns applies a host-invoked policy to one Scope/page. Linked Session
// runs are skipped: delete a closed Session atomically through SessionAdmin.
// The completion event time is used, not the age of a potentially long Run.
func RetainRuns(ctx context.Context, admin StateAdmin, scope Scope, policy RetentionPolicy) (RetentionReport, error) {
	var report RetentionReport
	if nilInterface(admin) || policy.Before.IsZero() {
		return report, ErrInvalidInput
	}
	page, e := admin.ListRuns(ctx, scope, RunQuery{After: policy.After, Limit: policy.Limit, Statuses: []RunStatus{RunCompleted, RunFailed, RunCanceled}})
	if e != nil {
		return report, e
	}
	report.Next = page.Next
	for _, run := range page.Runs {
		report.Scanned++
		if run.Scope != scope {
			return report, ErrInvalidState
		}
		completed := time.Time{}
		for _, event := range run.Journal {
			if event.Type == EventRunStatus && event.Status.Terminal() {
				completed = event.Time
			}
		}
		if !run.Status.Terminal() || run.SessionID != "" || completed.IsZero() || !completed.Before(policy.Before) {
			report.Skipped = append(report.Skipped, run.ID)
			continue
		}
		report.Candidates = append(report.Candidates, run.ID)
		if policy.DryRun {
			continue
		}
		if e = admin.DeleteRun(ctx, scope, run.ID, run.Revision); e != nil {
			if errors.Is(e, ErrBusy) || errors.Is(e, ErrConflict) {
				report.Skipped = append(report.Skipped, run.ID)
				continue
			}
			return report, e
		}
		report.Deleted = append(report.Deleted, run.ID)
	}
	return report, nil
}
