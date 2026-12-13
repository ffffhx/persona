package devices

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// HubUsageMachineID is the synthetic machine ID for Hub background model_usage entries
// merged into fleet token range summaries.
const HubUsageMachineID = "__hub__"

// usageRangeStore reads per-span, per-machine, per-model sums from persistent storage.
type usageRangeStore interface {
	UsageSpansByMachineModel(ctx context.Context, bounds []time.Time) ([]db.UsageSpanModelRow, error)
}

// UsageRangeMachine is one machine's (or the Hub's) summed tokens over a range.
type UsageRangeMachine struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Hub  bool   `json:"hub,omitempty"`
	UsageTokens
}

// UsageRangeModel is one model's summed tokens over a range, with previous-period comparison.
type UsageRangeModel struct {
	Name string `json:"name"`
	Hub  bool   `json:"hub,omitempty"`
	UsageTokens
	Previous *UsageTokens `json:"previous,omitempty"`
}

// UsageRangeDay is one calendar day in the user's zone with its total and per-model breakdown.
type UsageRangeDay struct {
	Date string `json:"date"` // 2006-01-02
	UsageTokens
	Models []UsageShare `json:"models,omitempty"`
}

// UsageRangeSummary is GET /api/v1/metrics/usage?range=today|7d|30d.
type UsageRangeSummary struct {
	Range         string              `json:"range"`
	Days          int                 `json:"days"`
	Zone          string              `json:"zone"`
	Stored        bool                `json:"stored"`
	ActiveDays    int                 `json:"active_days"`
	Total         UsageTokens         `json:"total"`
	PreviousTotal *UsageTokens        `json:"previous_total,omitempty"`
	Machines      []UsageRangeMachine `json:"machines"`
	Models        []UsageRangeModel   `json:"models"`
	Daily         []UsageRangeDay     `json:"daily"`
}

func usageRangeSpec(name string) (canonical string, days int, ok bool) {
	switch name {
	case "", "today":
		return "today", 1, true
	case "7d":
		return "7d", 7, true
	case "30d":
		return "30d", 30, true
	default:
		return "", 0, false
	}
}

func normalizeUsageModel(model string) string {
	m := strings.TrimSpace(model)
	if m == "" {
		return "unknown"
	}
	return m
}

// spansByMachineModel sums in-memory usage buckets into bounds grouped by span, machine, and model.
func (u *usageBook) spansByMachineModel(bounds []time.Time) []db.UsageSpanModelRow {
	if len(bounds) < 2 {
		return nil
	}
	type key struct {
		span    int
		machine string
		model   string
	}
	sums := map[key]*db.UsageSpanModelRow{}
	u.mu.Lock()
	for id, m := range u.machines {
		for k, b := range m.buckets {
			t := time.Unix(k.minute, 0)
			if t.Before(bounds[0]) || !t.Before(bounds[len(bounds)-1]) {
				continue
			}
			i := sort.Search(len(bounds), func(i int) bool { return bounds[i].After(t) }) - 1
			kk := key{span: i, machine: id, model: k.model}
			s := sums[kk]
			if s == nil {
				s = &db.UsageSpanModelRow{Span: i, Machine: id, Model: k.model}
				sums[kk] = s
			}
			s.Input += b.Input
			s.CacheWrite += b.CacheWrite
			s.CacheRead += b.CacheRead
			s.Output += b.Output
			s.Requests += b.Requests
		}
	}
	u.mu.Unlock()
	out := make([]db.UsageSpanModelRow, 0, len(sums))
	for _, s := range sums {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b db.UsageSpanModelRow) int {
		return cmp.Or(cmp.Compare(a.Span, b.Span), cmp.Compare(a.Machine, b.Machine), cmp.Compare(a.Model, b.Model))
	})
	return out
}

func (d *Devices) usageSpansByMachineModel(ctx context.Context, bounds []time.Time) ([]db.UsageSpanModelRow, bool, error) {
	if st, ok := d.opts.Store.(usageRangeStore); ok {
		rows, err := st.UsageSpansByMachineModel(ctx, bounds)
		return rows, true, err
	}
	return d.usage.spansByMachineModel(bounds), false, nil
}

// usageRange computes fleet token usage over today / 7d / 30d in the user's configured timezone,
// merging machine_usage and Hub background model_usage, along with daily[] breakdowns and
// previous-period totals.
func (d *Devices) usageRange(ctx context.Context, rangeName string, now time.Time) (UsageRangeSummary, error) {
	canonical, days, ok := usageRangeSpec(rangeName)
	if !ok {
		return UsageRangeSummary{}, errors.New("range is today, 7d or 30d")
	}
	loc := d.location()
	// 2*days natural calendar days in loc: [0..days-1] is previous period, [days..2*days-1] is current period.
	bounds := usageDayBounds(now, loc, 2*days)

	rows, stored, err := d.usageSpansByMachineModel(ctx, bounds)
	if err != nil {
		return UsageRangeSummary{}, err
	}

	out := UsageRangeSummary{
		Range:    canonical,
		Days:     days,
		Zone:     loc.String(),
		Stored:   stored,
		Machines: []UsageRangeMachine{},
		Models:   []UsageRangeModel{},
		Daily:    make([]UsageRangeDay, days),
	}
	dailyModels := make([]map[string]*UsageShare, days)
	for i := range days {
		out.Daily[i] = UsageRangeDay{Date: bounds[days+i].Format(time.DateOnly)}
		dailyModels[i] = map[string]*UsageShare{}
	}

	machineTotals := map[string]*UsageRangeMachine{}
	currModels := map[string]*UsageTokens{}
	prevModels := map[string]*UsageTokens{}
	hubModels := map[string]bool{}
	var prevTotal UsageTokens

	addSample := func(span int, machineID, rawModel string, tok UsageTokens, isHub bool) {
		if tok.Total() == 0 && tok.Requests == 0 {
			return
		}
		model := normalizeUsageModel(rawModel)
		if isHub {
			hubModels[model] = true
		}
		if span >= 0 && span < days {
			prevTotal.plus(tok)
			pm := prevModels[model]
			if pm == nil {
				pm = &UsageTokens{}
				prevModels[model] = pm
			}
			pm.plus(tok)
			return
		}
		if span < days || span >= 2*days {
			return
		}
		dayIdx := span - days
		out.Total.plus(tok)
		out.Daily[dayIdx].plus(tok)
		addUsageShare(dailyModels[dayIdx], model, tok)

		cm := currModels[model]
		if cm == nil {
			cm = &UsageTokens{}
			currModels[model] = cm
		}
		cm.plus(tok)

		mt := machineTotals[machineID]
		if mt == nil {
			mt = &UsageRangeMachine{ID: machineID, Hub: isHub}
			if !isHub {
				if m := d.machineByID(machineID); m != nil {
					mt.Name = m.cfg.Name
				}
			}
			machineTotals[machineID] = mt
		}
		mt.plus(tok)
	}

	for _, r := range rows {
		tok := UsageTokens{
			Input:      r.Input,
			CacheWrite: r.CacheWrite,
			CacheRead:  r.CacheRead,
			Output:     r.Output,
			Requests:   r.Requests,
		}
		addSample(r.Span, r.Machine, r.Model, tok, false)
	}

	// Merge Hub background model_usage (stored per UTC day). Align relative day offsets from now's UTC day
	// to today's slot (2*days-1) so Hub usage matches hubUsageCard consistently across timezones.
	if hst, ok := d.opts.Store.(hubModelUsageStore); ok {
		y, mo, dd := now.UTC().Date()
		todayUTC := time.Date(y, mo, dd, 0, 0, 0, 0, time.UTC)
		fromUTC := todayUTC.AddDate(0, 0, -(2*days - 1))
		hubRows, herr := hst.ModelUsageByModel(ctx, fromUTC, todayUTC)
		if herr != nil {
			d.logf("hub model usage range: %v", herr)
		} else {
			for _, r := range hubRows {
				ry, rm, rd := r.Day.UTC().Date()
				dayUTC := time.Date(ry, rm, rd, 0, 0, 0, 0, time.UTC)
				offset := int(todayUTC.Sub(dayUTC) / (24 * time.Hour))
				span := 2*days - 1 - offset
				tok := UsageTokens{
					Input:      r.InputTokens,
					CacheWrite: r.CacheCreationInputTokens,
					CacheRead:  r.CacheReadInputTokens,
					Output:     r.OutputTokens,
					Requests:   int(r.Calls),
				}
				addSample(span, HubUsageMachineID, r.Model, tok, true)
			}
		}
	}

	hasPrevious := stored || prevTotal.Total() > 0 || prevTotal.Requests > 0 || days == 1
	if hasPrevious {
		pt := prevTotal
		out.PreviousTotal = &pt
	}

	for i := range days {
		out.Daily[i].Models = sortUsageShares(dailyModels[i])
		if out.Daily[i].Total() > 0 {
			out.ActiveDays++
		}
	}

	for _, mt := range machineTotals {
		out.Machines = append(out.Machines, *mt)
	}
	slices.SortFunc(out.Machines, func(a, b UsageRangeMachine) int {
		return cmp.Or(cmp.Compare(b.Total(), a.Total()), cmp.Compare(a.ID, b.ID))
	})

	modelNames := map[string]struct{}{}
	for name := range currModels {
		modelNames[name] = struct{}{}
	}
	if hasPrevious {
		for name := range prevModels {
			modelNames[name] = struct{}{}
		}
	}
	for name := range modelNames {
		var curr UsageTokens
		if c := currModels[name]; c != nil {
			curr = *c
		}
		var prev *UsageTokens
		if hasPrevious {
			p := UsageTokens{}
			if pm := prevModels[name]; pm != nil {
				p = *pm
			}
			prev = &p
		}
		if curr.Total() == 0 && curr.Requests == 0 && (prev == nil || (prev.Total() == 0 && prev.Requests == 0)) {
			continue
		}
		out.Models = append(out.Models, UsageRangeModel{
			Name:        name,
			Hub:         hubModels[name],
			UsageTokens: curr,
			Previous:    prev,
		})
	}
	slices.SortFunc(out.Models, func(a, b UsageRangeModel) int {
		var aPrev, bPrev int64
		if a.Previous != nil {
			aPrev = a.Previous.Total()
		}
		if b.Previous != nil {
			bPrev = b.Previous.Total()
		}
		return cmp.Or(cmp.Compare(b.Total(), a.Total()), cmp.Compare(bPrev, aPrev), cmp.Compare(a.Name, b.Name))
	})

	return out, nil
}

// handleMetricsUsage serves GET /api/v1/metrics/usage?range=today|7d|30d.
func (d *Devices) handleMetricsUsage(w http.ResponseWriter, r *http.Request) {
	rangeName := r.URL.Query().Get("range")
	if _, _, ok := usageRangeSpec(rangeName); !ok {
		writeErr(w, http.StatusBadRequest, errors.New("range is today, 7d or 30d"))
		return
	}
	out, err := d.usageRange(r.Context(), rangeName, time.Now())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, map[string]any{"usage": out})
}
