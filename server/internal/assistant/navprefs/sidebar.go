package navprefs

import (
	"fmt"
	"slices"
)

const protectedSidebarPage = "settings"

func isProtectedSidebarPage(key string) bool {
	return sidebarPageKey(key) == protectedSidebarPage
}

func validSidebarPage(key string) bool {
	return key != "" && ValidStartPage(key)
}

func checkSidebarOmitted(keys []string) error {
	if len(keys) > PagesMost {
		return fmt.Errorf("sidebar_omitted: at most %d pages", PagesMost)
	}
	for _, key := range keys {
		if !canOmitPage(key) {
			return fmt.Errorf("sidebar_omitted: cannot omit %q", key)
		}
	}
	return nil
}

func canOmitPage(key string) bool {
	return validSidebarPage(key) && !isProtectedSidebarPage(key)
}

// DefaultSidebarEnabled lists the built-in pages shown by default on fresh and upgraded legacy accounts until the user
// explicitly hides them. Tasks and Personal To-dos stand in To-dos' place while it is split.
func DefaultSidebarEnabled() []string {
	return []string{"home", "health", "inbox", "todos", "tasks", "personal-todos", "routines", "kb", "machines", "settings"}
}

func checkSidebarEnabled(keys []string) error {
	if len(keys) > PagesMost {
		return fmt.Errorf("sidebar_enabled: at most %d pages", PagesMost)
	}
	for _, key := range keys {
		if !validSidebarPage(key) {
			return fmt.Errorf("sidebar_enabled: invalid page %q", key)
		}
	}
	return nil
}

func ProjectSidebarOmitted(keys []string) []string {
	if keys == nil {
		return nil
	}
	out := make([]string, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		key = sidebarPageKey(key)
		if canOmitPage(key) && !seen[key] {
			out = append(out, key)
			seen[key] = true
		}
	}
	return out
}

func ProjectSidebarEnabled(keys []string) []string {
	if keys == nil {
		return nil
	}
	out := make([]string, 0, len(keys)+1)
	seen := make(map[string]bool, len(keys)+1)
	for _, key := range keys {
		key = sidebarPageKey(key)
		if validSidebarPage(key) && !seen[key] {
			out = append(out, key)
			seen[key] = true
		}
	}
	if !seen[protectedSidebarPage] {
		if len(out) < PagesMost {
			out = append(out, protectedSidebarPage)
		} else if PagesMost > 0 {
			out[PagesMost-1] = protectedSidebarPage
		}
	}
	return out
}

func EditSidebarOmitted(stored []string, op, page string) ([]string, error) {
	page = sidebarPageKey(page)
	if !canOmitPage(page) {
		return nil, fmt.Errorf("sidebar_omitted: cannot omit %q", page)
	}
	keys := ProjectSidebarOmitted(stored)
	index := slices.Index(keys, page)
	switch op {
	case "omit_page":
		if index < 0 {
			keys = append(keys, page)
		}
	case "restore_page":
		if index >= 0 {
			keys = slices.Delete(keys, index, index+1)
		}
		if keys == nil {
			keys = []string{}
		}
	default:
		return nil, fmt.Errorf("unknown sidebar operation %q", op)
	}
	return keys, checkSidebarOmitted(keys)
}

func EditSidebarEnabled(stored []string, op, page string) ([]string, error) {
	page = sidebarPageKey(page)
	if !validSidebarPage(page) {
		return nil, fmt.Errorf("sidebar_enabled: invalid page %q", page)
	}
	keys := ProjectSidebarEnabled(stored)
	if keys == nil {
		keys = []string{protectedSidebarPage}
	}
	index := slices.Index(keys, page)
	switch op {
	case "enable_page":
		if index < 0 {
			keys = append(keys, page)
		}
	case "disable_page":
		if isProtectedSidebarPage(page) {
			return nil, fmt.Errorf("sidebar_enabled: cannot disable %q", page)
		}
		if index >= 0 {
			keys = slices.Delete(keys, index, index+1)
		}
	default:
		return nil, fmt.Errorf("unknown sidebar operation %q", op)
	}
	return keys, checkSidebarEnabled(keys)
}

// ShowPages updates the stored arrangement for a shortcut announced by the
// assistant. Only its placement changes. Visibility remains the owner's choice.
func (r *Record) ShowPages(keys []string) (bool, error) {
	pages := Pages{Order: []string{}, Shown: []string{}, Hidden: []string{}}
	if r.Pages != nil {
		pages = *r.Pages
	}
	shown := slices.Clone(pages.Shown)
	for _, k := range keys {
		if !slices.Contains(shown, k) {
			shown = append(shown, k)
		}
	}
	hidden := slices.DeleteFunc(slices.Clone(pages.Hidden), func(k string) bool { return slices.Contains(keys, k) })
	if len(shown) == len(pages.Shown) && len(hidden) == len(pages.Hidden) {
		return false, nil
	}
	pages.Shown, pages.Hidden = shown, hidden
	if pages.Order == nil {
		pages.Order = []string{}
	}
	if pages.Hidden == nil {
		pages.Hidden = []string{}
	}
	if err := pages.Check(); err != nil {
		return false, err
	}
	r.Pages = &pages
	return true, nil
}
