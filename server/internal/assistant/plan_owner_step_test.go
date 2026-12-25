//go:build !assistant_shard || assistant_todo

package assistant

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Owner-step plans (money, outward, irreversible) wait for Start from main or a lead and push at P0 decision.
func TestOwnerStepKeepsTheCard(t *testing.T) {
	for step, want := range map[string]struct {
		source string
		kind   int
	}{
		ownerStepMoney:        {cardPlanMoney, cardCatMoney},
		ownerStepOutward:      {cardPlanOutward, cardCatOutward},
		ownerStepIrreversible: {cardPlanIrreversible, cardCatIrreversible},
	} {
		for _, self := range []string{"conv1", "lead1"} {
			s, f := newQuietService(t)
			s.mainPlansWait = false
			setSettings(t, s, func(v *Settings) { v.Leaders = []string{"lead1"} })
			f.known["lead1"] = true
			ctx := context.Background()
			res, err := s.toolTaskPlan(ctx, self, planArgsWithStep(t, step))
			if err != nil {
				t.Fatalf("%s %s: %v", self, step, err)
			}
			if strings.Contains(res, "without asking") || !strings.Contains(res, "card") {
				t.Fatalf("%s %s: the plan did not wait on its card: %s", self, step, res)
			}
			if s.todos.mu.RLock(); len(s.todos.todos) != 0 {
				s.todos.mu.RUnlock()
				t.Fatalf("%s %s: task(s) started before the owner's Start", self, step)
			}
			s.todos.mu.RUnlock()
			if got := f.pushed(); len(got) != 1 || got[0].Level != assistantwire.LevelP0 || got[0].GateClass != assistantwire.PushGateDecision {
				t.Fatalf("%s %s: the card, with the owner away, pushes once at P0 decision: %+v", self, step, got)
			}
			if c := cardsToday(t, s)[want.source]; c.Category != want.kind || c.N != 1 {
				t.Errorf("%s %s: counted %+v, want %s kind %d once", self, step, c, want.source, want.kind)
			}
		}
	}
}
