package backup

import (
	"context"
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
	mine := lockFile{Time: time.Now(), Hostname: r.fs.Host(), PID: os.Getpid()}
	if current, err := user.Current(); err == nil {
		mine.Username = current.Username
		if uid, err := strconv.Atoi(current.Uid); err == nil {
			mine.UID = uint32(uid)
		}
	}
	id, err := r.saveJSON(ctx, locksDir, mine)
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
