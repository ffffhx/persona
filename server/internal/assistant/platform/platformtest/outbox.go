package platformtest

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// Outbox is the assistant's outbox store in memory; its zero value is an empty one. The outbox's kinds are its
// caller's to name: Add takes the kind whose items go stale, so nothing here repeats the outbox's constants. A test
// wraps it with the method that names that kind (the root package's memOutbox).
type Outbox struct {
	mu    sync.Mutex
	seq   int64
	items []db.OutboxItem
}

// Add keeps it, unless an item of its id is kept already, as the newest. It then drops the items of the kind stale
// that were made before staleBefore, and all but the newest keep items of it's own kind.
func (m *Outbox) Add(it db.OutboxItem, stale string, keep int, staleBefore time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if slices.ContainsFunc(m.items, func(x db.OutboxItem) bool { return x.ID == it.ID }) {
		return nil
	}
	m.seq++
	it.Seq = m.seq
	if it.CreatedAt.IsZero() {
		it.CreatedAt = time.Now()
	}
	m.items = append(m.items, it)
	m.items = slices.DeleteFunc(m.items, func(x db.OutboxItem) bool { return x.Kind == stale && x.CreatedAt.Before(staleBefore) })
	n := 0
	for i := len(m.items) - 1; i >= 0; i-- {
		if m.items[i].Kind == it.Kind {
			if n++; n > keep {
				m.items = slices.Delete(m.items, i, i+1)
			}
		}
	}
	return nil
}

func (m *Outbox) OutboxCount(context.Context) (int, error) { return m.Len(), nil }

func (m *Outbox) OutboxItems(ctx context.Context, limit int) ([]db.OutboxItem, error) {
	return m.OutboxItemsAfter(ctx, 0, limit)
}

func (m *Outbox) OutboxItemsAfter(_ context.Context, after int64, limit int) ([]db.OutboxItem, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	start := 0
	for start < len(m.items) && m.items[start].Seq <= after {
		start++
	}
	return slices.Clone(m.items[start:min(start+limit, len(m.items))]), nil
}

func (m *Outbox) OutboxDone(_ context.Context, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.items = slices.DeleteFunc(m.items, func(x db.OutboxItem) bool { return slices.Contains(ids, x.ID) })
	return nil
}

// Len is how many items are kept.
func (m *Outbox) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.items)
}
