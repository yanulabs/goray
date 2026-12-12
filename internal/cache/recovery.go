package cache

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	modernsqlite "modernc.org/sqlite"
)

const (
	sqliteCorrupt = 11
	sqliteNotADB  = 26

	quarantineAttempts = 100
)

// QuarantineEvent records a database file that SQLite reported as corrupt or
// not a database. The file is renamed, never deleted, so user data survives for
// manual recovery.
type QuarantineEvent struct {
	Database        string `json:"database"`
	Path            string `json:"path"`
	QuarantinedPath string `json:"quarantined_path"`
	Reason          string `json:"reason"`
}

// Warning is a user-facing one-line description of the recovery.
func (e QuarantineEvent) Warning() string {
	scope := "working cache"
	if e.Database == "summary" {
		scope = "summary cache"
	}
	recovery := "The quarantined copy is preserved for inspection."
	if e.Database == "summary" {
		recovery = "Saved summaries are preserved in the quarantined copy; remove it with 'goray db rm --db " + e.QuarantinedPath + "' when no longer needed."
	}
	return fmt.Sprintf("%s %s was unusable (%s); moved to %s and recreated. %s",
		scope, e.Path, e.Reason, e.QuarantinedPath, recovery)
}

// isCorruptDBError reports whether err is SQLite's corruption/not-a-database
// signal. The error code is authoritative; the text fallback covers driver
// versions and wrappers that drop the typed error.
func isCorruptDBError(err error) bool {
	if err == nil {
		return false
	}
	var sqliteErr *modernsqlite.Error
	if errors.As(err, &sqliteErr) {
		switch sqliteErr.Code() & 0xff {
		case sqliteCorrupt, sqliteNotADB:
			return true
		}
	}
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "file is not a database") ||
		strings.Contains(message, "database disk image is malformed") ||
		strings.Contains(message, "database is corrupt")
}

// quarantineDatabase renames path and its SQLite sidecars to a unique
// timestamped sibling. Sidecars move first and are rolled back if the main file
// cannot move, so a recreated database never inherits stale WAL frames.
func quarantineDatabase(path, database, reason string) (QuarantineEvent, error) {
	event := QuarantineEvent{Database: database, Path: path, Reason: reason}
	if path == "" || path == ":memory:" {
		return event, fmt.Errorf("cannot quarantine %q database at %q", database, path)
	}
	target := quarantineTarget(path)
	var moved []fileMove
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		from := path + suffix
		if _, err := os.Stat(from); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return event, fmt.Errorf("inspect %s: %w", from, err)
		}
		to := target + suffix
		if err := os.Rename(from, to); err != nil {
			rollbackMoves(moved)
			return event, fmt.Errorf("quarantine %s: %w", from, err)
		}
		moved = append(moved, fileMove{from: from, to: to})
	}
	if err := os.Rename(path, target); err != nil {
		rollbackMoves(moved)
		return event, fmt.Errorf("quarantine %s: %w", path, err)
	}
	event.QuarantinedPath = target
	return event, nil
}

type fileMove struct{ from, to string }

func rollbackMoves(moved []fileMove) {
	for i := len(moved) - 1; i >= 0; i-- {
		_ = os.Rename(moved[i].to, moved[i].from)
	}
}

// quarantineTarget returns a path that does not exist yet. The timestamp uses
// UTC and no colons so the name is portable across Windows, macOS, and Linux.
func quarantineTarget(path string) string {
	stamp := time.Now().UTC().Format("20060102T150405.000000000Z")
	target := path + ".corrupt-" + stamp
	for i := 1; i < quarantineAttempts; i++ {
		if _, err := os.Stat(target); os.IsNotExist(err) {
			return target
		}
		target = fmt.Sprintf("%s.corrupt-%s-%d", path, stamp, i)
	}
	return target
}

// openFailure names the offending file and gives the documented removal
// remedy instead of surfacing a bare SQLite message.
func openFailure(database, path string, err error) error {
	if path == "" || path == ":memory:" {
		return fmt.Errorf("open %s database: %w", database, err)
	}
	return fmt.Errorf("open %s database %s: %w; fix permissions or run 'goray db rm' (or 'goray db rm --db %s') to remove it",
		database, path, err, path)
}
