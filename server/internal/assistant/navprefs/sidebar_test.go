package navprefs_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/navprefs"
)

func TestShowPagesKeepsTheStoredChecklistWhilePublishingBothKeys(t *testing.T) {
	record := navprefs.Record{Pages: &navprefs.Pages{Hidden: []string{"todos", "inbox"}}}
	changed, err := record.ShowPages([]string{"inbox"})
	if err != nil || !changed || !slices.Equal(record.Pages.Shown, []string{"inbox"}) {
		t.Fatalf("show inbox: %+v, %v", record.Pages, err)
	}
	view := record.SplitView()
	if !slices.Equal(view.Pages.Hidden, []string{"personal-todos", "todos"}) ||
		!slices.Equal(record.Pages.Hidden, []string{"todos"}) || view.SidebarEnabled != nil {
		t.Fatalf("projection changed stored pages or opted in: %+v, %+v", record.Pages, view)
	}
	if changed, err := record.ShowPages([]string{"inbox"}); err != nil || changed {
		t.Fatalf("show twice: %v, %v", changed, err)
	}
}

func TestSidebarOmittedRecord(t *testing.T) {
	for _, wire := range []string{`{}`, `{"sidebar_omitted":[]}`, `{"sidebar_omitted":["inbox"]}`, `{"sidebar_omitted":["settings"]}`, `{"sidebar_enabled":[]}`, `{"sidebar_enabled":["home","settings"]}`} {
		var record navprefs.Record
		if err := json.Unmarshal([]byte(wire), &record); err != nil {
			t.Fatal(err)
		}
		if got, err := json.Marshal(record); err != nil || string(got) != wire {
			t.Fatalf("round trip %s: %s, %v", wire, got, err)
		}
	}
	for _, invalid := range [][]string{{""}, {"p:bad"}, slices.Repeat([]string{"home"}, navprefs.PagesMost+1)} {
		if err := (navprefs.Record{Pages: &navprefs.Pages{}, SidebarOmitted: invalid}).Check(); err == nil {
			t.Errorf("accepted invalid omitted mask: %v", invalid)
		}
		if err := (navprefs.Record{SidebarEnabled: invalid}).Check(); err == nil {
			t.Errorf("accepted invalid enabled set: %v", invalid)
		}
	}
	pages := &navprefs.Pages{Shown: []string{"inbox"}, Hidden: []string{"tasks"}}
	record := navprefs.Record{Pages: pages}
	changed := record.Apply(navprefs.Record{
		SidebarOmitted: []string{"knowledge", "kb", "schedules", "todos", "tasks", "personal-todos", "settings"},
		SidebarEnabled: []string{"knowledge", "kb", "schedules", "settings"},
	})
	wantOmitted := []string{"kb", "routines", "todos", "tasks", "personal-todos"}
	wantEnabled := []string{"kb", "routines", "settings"}
	if !slices.Equal(changed.SidebarOmitted, wantOmitted) || !slices.Equal(record.SidebarOmitted, wantOmitted) ||
		!slices.Equal(changed.SidebarEnabled, wantEnabled) || !slices.Equal(record.SidebarEnabled, wantEnabled) ||
		changed.Pages != nil || record.Pages != pages {
		t.Fatalf("mask/enabled changed the arrangement: %+v, %+v", record, changed)
	}
	if got := navprefs.ProjectSidebarOmitted([]string{"settings"}); !reflect.DeepEqual(got, []string{}) {
		t.Fatalf("projected protected settings: %#v", got)
	}
	enabled, err := navprefs.EditSidebarEnabled(nil, "enable_page", "knowledge")
	if err != nil || !slices.Equal(enabled, []string{"settings", "kb"}) {
		t.Fatalf("enable_page knowledge: %v, %v", enabled, err)
	}
	enabled, err = navprefs.EditSidebarEnabled(enabled, "enable_page", "settings")
	if err != nil || !slices.Equal(enabled, []string{"settings", "kb"}) {
		t.Fatalf("enable_page settings: %v, %v", enabled, err)
	}
	enabled, err = navprefs.EditSidebarEnabled(enabled, "disable_page", "kb")
	if err != nil || !slices.Equal(enabled, []string{"settings"}) {
		t.Fatalf("disable_page kb: %v, %v", enabled, err)
	}
	if _, err := navprefs.EditSidebarEnabled(enabled, "disable_page", "settings"); err == nil {
		t.Fatal("disable_page settings unexpectedly succeeded")
	}
}

func TestSettingsProtectedAgainstHiding(t *testing.T) {
	if err := (navprefs.Record{SidebarOmitted: []string{"settings"}}).Check(); err == nil {
		t.Fatal("Check accepted omitting protected settings page")
	}
	if got := navprefs.ProjectSidebarOmitted([]string{"settings", "inbox"}); !slices.Equal(got, []string{"inbox"}) {
		t.Fatalf("ProjectSidebarOmitted kept settings: %v", got)
	}
	if _, err := navprefs.EditSidebarOmitted(nil, "omit_page", "settings"); err == nil {
		t.Fatal("EditSidebarOmitted allowed omitting settings")
	}
	if _, err := navprefs.EditSidebarEnabled([]string{"home", "settings"}, "disable_page", "settings"); err == nil {
		t.Fatal("EditSidebarEnabled allowed disabling settings")
	}
	if got := navprefs.ProjectSidebarEnabled([]string{"home"}); !slices.Equal(got, []string{"home", "settings"}) {
		t.Fatalf("ProjectSidebarEnabled dropped protected settings: %v", got)
	}
	if got := navprefs.ProjectSidebarEnabled([]string{}); !slices.Equal(got, []string{"settings"}) {
		t.Fatalf("ProjectSidebarEnabled on empty list dropped protected settings: %v", got)
	}
	var record navprefs.Record
	changed := record.Apply(navprefs.Record{SidebarEnabled: []string{"home"}})
	if !slices.Contains(changed.SidebarEnabled, "settings") || !slices.Contains(record.SidebarEnabled, "settings") {
		t.Fatalf("Record.Apply allowed sidebar_enabled without settings: changed=%v stored=%v", changed.SidebarEnabled, record.SidebarEnabled)
	}
	reset := record.Apply(navprefs.Record{SidebarEnabled: []string{}})
	if !slices.Equal(reset.SidebarEnabled, navprefs.DefaultSidebarEnabled()) {
		t.Fatalf("Record.Apply empty reset did not restore defaults: %v", reset.SidebarEnabled)
	}
}
