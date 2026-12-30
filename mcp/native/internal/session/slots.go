package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// ErrBusy indicates that all slots in the requested provider pool are currently held.
var ErrBusy = errors.New("BUSY")

var poolPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,47}$`)

// ValidPool reports whether name is a safe provider pool identifier.
func ValidPool(name string) bool {
	return poolPattern.MatchString(name)
}

// Reserve acquires one non-blocking OS file lock from the named provider pool
// under state/slots/<pool>. The OS releases the lock automatically on process
// exit. Never unlink a slot another process may hold.
func Reserve(home, pool string, limit int) (*os.File, error) {
	if !ValidPool(pool) || limit < 1 || limit > 256 {
		return nil, fmt.Errorf("invalid worker pool")
	}
	dir := filepath.Join(home, "state", "slots", pool)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	for n := 0; n < limit; n++ {
		f, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("%d.lock", n)), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err = lock(f); err == nil {
			return f, nil
		}
		f.Close()
		if !lockBusy(err) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("%w: %s capacity reached", ErrBusy, pool)
}

// SlotsBusy reports whether any worker slot across all configured provider
// pools is currently held by a running job. It never creates or removes lock files.
func SlotsBusy(home string) bool {
	root := filepath.Join(home, "state", "slots")
	pools, err := os.ReadDir(root)
	if err != nil {
		return false
	}
	for _, p := range pools {
		if !p.IsDir() {
			continue
		}
		dir := filepath.Join(root, p.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			f, err := os.OpenFile(filepath.Join(dir, e.Name()), os.O_RDWR, 0600)
			if err != nil {
				continue
			}
			err = lock(f)
			f.Close()
			if err != nil && lockBusy(err) {
				return true
			}
		}
	}
	return false
}
