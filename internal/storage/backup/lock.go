package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"strconv"
	"time"
)

type lockFile struct {
	Time      time.Time `json:"time"`
	Exclusive bool      `json:"exclusive"`
	Hostname  string    `json:"hostname"`
	Username  string    `json:"username"`
	PID       int       `json:"pid"`
	UID       uint32    `json:"uid,omitempty"`
	GID       uint32    `json:"gid,omitempty"`
}

// staleLock is when restic stops caring about a lock.
const staleLock = 30 * time.Minute

// ErrBusy says that another program uses the repository.
var ErrBusy = errors.New("another program uses the repository")

// lockAlone takes the repository for this program alone, as restic does
// before it removes data.
func (r *Repository) lockAlone(ctx context.Context) (func(), error) {
	if err := r.othersHold(ID{}); err != nil {
		return nil, err
	}
	mine, err := r.saveJSON(ctx, locksDir, r.lockFile(true))
	if err != nil {
		return nil, err
	}
	release := func() {
		if err := r.fs.Remove(r.fileName(locksDir, mine)); err != nil {
			// A lock left behind goes stale on its own.
			return
		}
	}
	// Someone who looked at the same time sees this lock too; both step back.
	if err := r.othersHold(mine); err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// othersHold says whether a lock other than mine is fresh.
func (r *Repository) othersHold(mine ID) error {
	ids, err := r.list(locksDir)
	if err != nil {
		return err
	}
	for _, id := range ids {
		var other lockFile
		if id == mine || r.loadJSON(locksDir, id, &other) != nil {
			continue
		}
		if time.Since(other.Time) < staleLock {
			return fmt.Errorf("%w: %s@%s since %s", ErrBusy, other.Username, other.Hostname, other.Time.Format(time.Kitchen))
		}
	}
	return nil
}

// leftoverAge is when a file in tmp/ is no longer being written.
const leftoverAge = time.Hour

// removeLeftovers removes stale locks and files that a write cut short left
// in tmp/.
func (r *Repository) removeLeftovers(now time.Time) {
	for _, dir := range []string{tmpDir, locksDir} {
		entries, err := r.fs.ReadDir(r.at(dir))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			old := now.Sub(entry.ModTime()) > leftoverAge
			if dir == locksDir {
				var lock lockFile
				id, err := ParseID(entry.Name())
				old = err == nil && r.loadJSON(locksDir, id, &lock) == nil && now.Sub(lock.Time) > staleLock
			}
			if old && entry.Mode().IsRegular() {
				if err := r.fs.Remove(r.at(dir, entry.Name())); err != nil {
					continue
				}
			}
		}
	}
}

func (r *Repository) lockFile(exclusive bool) lockFile {
	mine := lockFile{Time: time.Now(), Exclusive: exclusive, Hostname: r.fs.Host(), PID: os.Getpid()}
	if current, err := user.Current(); err == nil {
		mine.Username = current.Username
		if uid, err := strconv.Atoi(current.Uid); err == nil {
			mine.UID = uint32(uid)
		}
	}
	return mine
}

// lock takes a lock that others may share, as restic does before it adds to
// a repository, and refuses when someone holds the repository alone. The
// returned function lets it go.
func (r *Repository) lock(ctx context.Context) (func(), error) {
	ids, err := r.list(locksDir)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		var other lockFile
		if r.loadJSON(locksDir, id, &other) != nil {
			continue
		}
		if other.Exclusive && time.Since(other.Time) < staleLock {
			return nil, fmt.Errorf("%s@%s holds the repository alone since %s (lock %s); try again later", other.Username, other.Hostname, other.Time.Format(time.Kitchen), id.Short())
		}
	}
	id, err := r.saveJSON(ctx, locksDir, r.lockFile(false))
	if err != nil {
		return nil, err
	}
	return func() {
		if err := r.fs.Remove(r.fileName(locksDir, id)); err != nil {
			// A lock left behind goes stale on its own.
			return
		}
	}, nil
}
