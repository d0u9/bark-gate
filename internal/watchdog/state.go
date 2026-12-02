package watchdog

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// record is the saved state of one principal. Only principals that are lost
// or have queued alerts are saved; the others start fresh after a restart.
type record struct {
	Lost     bool      `json:"lost"`
	LastSeen time.Time `json:"last_seen,omitzero"`
	Pending  []alert   `json:"pending,omitempty"`
}

// checkDir fails if the state file's directory does not exist, so a wrong
// path stops startup instead of failing every save.
func checkDir(file string) error {
	if fi, err := os.Stat(filepath.Dir(file)); err != nil || !fi.IsDir() {
		return fmt.Errorf("watchdog.state_file: directory %s does not exist", filepath.Dir(file))
	}
	return nil
}

// readState reads the state file. A missing file is no state; an unreadable
// or corrupt one is logged and treated as no state.
func readState(file string, log *slog.Logger) map[string]record {
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var saved map[string]record
	if err == nil {
		err = json.Unmarshal(data, &saved)
	}
	if err != nil {
		log.Warn("watchdog state unreadable, starting without it")
		return nil
	}
	return saved
}

// save writes the state file if the state changed since the last save. A
// failed save is logged and retried on the next check.
func (w *Watchdog) save() {
	w.mu.Lock()
	if w.file == "" || !w.dirty {
		w.mu.Unlock()
		return
	}
	saved := map[string]record{}
	for name, s := range w.targets {
		if s.lost || len(s.pending) > 0 {
			r := record{Lost: s.lost, Pending: s.pending}
			if s.lost {
				r.LastSeen = s.last
			}
			saved[name] = r
		}
	}
	data, err := json.Marshal(saved)
	w.mu.Unlock()
	if err == nil {
		err = writeAtomic(w.file, data)
	}
	if err != nil {
		w.log.Warn("watchdog state not saved", "error", err.Error())
		return
	}
	w.mu.Lock()
	w.dirty = false // only Check changes state that is saved, and Check is serial
	w.mu.Unlock()
}

// writeAtomic replaces file with data through a temporary file in the same
// directory, so a crash leaves either the old or the new content.
func writeAtomic(file string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), filepath.Base(file)+".tmp-*") // mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // fails harmlessly after the rename
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), file)
}
