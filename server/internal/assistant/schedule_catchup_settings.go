package assistant

import "time"

const (
	defaultCatchupWindowMinutes = 4 * 60
	maxCatchupWindowMinutes     = 24 * 60
)

func (t Task) catchupWindowMinutes() int {
	if t.CatchupWindowMinutes == nil {
		return defaultCatchupWindowMinutes
	}
	return max(0, min(*t.CatchupWindowMinutes, maxCatchupWindowMinutes))
}

func (t *Task) clearPendingCatchup() {
	t.ScheduledFor = time.Time{}
	t.CatchupDeadline = time.Time{}
}
