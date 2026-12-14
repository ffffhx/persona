package update

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// RetireExecutable publishes a fully synced stage on Windows. Both renames
// stay on the same volume. move must refuse to overwrite a concurrent install.
func RetireExecutable(stage, target, old string, move func(string, string) error) error {
	if err := move(target, old); err != nil {
		return err
	}
	if err := move(stage, target); err != nil {
		if restore := move(old, target); restore != nil {
			return errors.Join(err, fmt.Errorf("restore %s from %s: %w", target, old, restore))
		}
		return err
	}
	return nil
}

// PublishExecutable is also used by Persona Link's offline installer. Prefer a
// single atomic rename for an idle file. A running Windows image needs two.
func PublishExecutable(stage, target string) error {
	err := os.Rename(stage, target)
	if err == nil || runtime.GOOS != "windows" || !strings.EqualFold(filepath.Ext(target), ".exe") {
		return err
	}
	if st, e := os.Lstat(target); e != nil || !st.Mode().IsRegular() {
		return err
	}
	return RetireExecutable(stage, target, target+".persona-update.old", MoveExecutable)
}

// CleanExecutable removes only our own retired image once the new one exists.
func CleanExecutable(target string) {
	if runtime.GOOS != "windows" {
		return
	}
	if st, err := os.Stat(target); err == nil && st.Mode().IsRegular() {
		_ = os.Remove(target + ".persona-update.old")
	}
}
