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
	LastSeen time.Time `json:"last_seen"` // read only when Lost
	Pending  []alert   `json:"pending,omitempty"`
}

// CheckStateFile reports what stops file from serving as the state file:
// its directory must exist and accept new files, and the file, if present,
// must be readable. A corrupt file is only logged. Startup and -check both
// run these checks; they leave no file behind. An empty file is not checked.
func CheckStateFile(file string, log *slog.Logger) error {
	if file == "" {
		return nil
	}
	_, err := openState(file, log)
	return err
}

// openState runs the CheckStateFile checks and returns the saved state. A
// missing file is no state; a corrupt one is logged and treated as no state.
func openState(file string, log *slog.Logger) (map[string]record, error) {
	dir := filepath.Dir(file)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("watchdog.state_file: directory %s does not exist", dir)
	}
	probe, err := os.CreateTemp(dir, filepath.Base(file)+".tmp-*")
	if err != nil {
		return nil, fmt.Errorf("watchdog.state_file: directory %s is not writable", dir)
	}
	probe.Close()
	os.Remove(probe.Name())
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("watchdog.state_file: %s is not readable", file)
	}
	var saved map[string]record
	if json.Unmarshal(data, &saved) != nil {
		log.Warn("watchdog state unreadable, starting without it")
		return nil, nil
	}
	return saved, nil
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
			saved[name] = record{Lost: s.lost, LastSeen: s.last, Pending: s.pending}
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
