package backup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Snapshot is one backup.
type Snapshot struct {
	Time           time.Time `json:"time"`
	Parent         *ID       `json:"parent,omitempty"`
	Tree           *ID       `json:"tree"`
	Paths          []string  `json:"paths"`
	Hostname       string    `json:"hostname,omitempty"`
	Username       string    `json:"username,omitempty"`
	UID            uint32    `json:"uid,omitempty"`
	GID            uint32    `json:"gid,omitempty"`
	Excludes       []string  `json:"excludes,omitempty"`
	Tags           []string  `json:"tags,omitempty"`
	Original       *ID       `json:"original,omitempty"`
	ProgramVersion string    `json:"program_version,omitempty"`
	Summary        *Summary  `json:"summary,omitempty"`

	// ID is the snapshot's own; it is no part of the file.
	ID ID `json:"-"`
}

// Summary is what a backup did.
type Summary struct {
	BackupStart     time.Time `json:"backup_start"`
	BackupEnd       time.Time `json:"backup_end"`
	FilesNew        uint      `json:"files_new"`
	FilesChanged    uint      `json:"files_changed"`
	FilesUnmodified uint      `json:"files_unmodified"`
	DirsNew         uint      `json:"dirs_new"`
	DirsChanged     uint      `json:"dirs_changed"`
	DirsUnmodified  uint      `json:"dirs_unmodified"`
	DataBlobs       int       `json:"data_blobs"`
	TreeBlobs       int       `json:"tree_blobs"`
	DataAdded       uint64    `json:"data_added"`
	TotalFiles      uint      `json:"total_files_processed"`
	TotalBytes      uint64    `json:"total_bytes_processed"`
}

// Snapshots are those of the repository, the oldest first.
func (r *Repository) Snapshots(ctx context.Context) ([]Snapshot, error) {
	ids, err := r.list(snapshotsDir)
	if err != nil {
		return nil, err
	}
	snapshots := make([]Snapshot, 0, len(ids))
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var s Snapshot
		if err := r.loadJSON(snapshotsDir, id, &s); err != nil {
			return nil, err
		}
		s.ID = id
		snapshots = append(snapshots, s)
	}
	slices.SortFunc(snapshots, func(a, b Snapshot) int { return a.Time.Compare(b.Time) })
	return snapshots, nil
}

// ErrNoSnapshot says that no snapshot matches.
var ErrNoSnapshot = errors.New("no snapshot matches")

// FindSnapshot returns the snapshot an ID or its beginning names, or with
// "latest" the newest one, of host when it is given.
func (r *Repository) FindSnapshot(ctx context.Context, name, host string) (Snapshot, error) {
	snapshots, err := r.Snapshots(ctx)
	if err != nil {
		return Snapshot{}, err
	}
	var found []Snapshot
	for _, s := range snapshots {
		if host != "" && s.Hostname != host {
			continue
		}
		if name == "latest" || name == "" || strings.HasPrefix(s.ID.String(), strings.ToLower(name)) {
			found = append(found, s)
		}
	}
	switch {
	case len(found) == 0:
		return Snapshot{}, fmt.Errorf("%w %q", ErrNoSnapshot, name)
	case name == "latest" || name == "":
		return found[len(found)-1], nil
	case len(found) > 1:
		return Snapshot{}, fmt.Errorf("%d snapshots start with %q; give more of the ID", len(found), name)
	}
	return found[0], nil
}

func (s Snapshot) String() string {
	line := fmt.Sprintf("%s  %s  %s  %s", s.ID.Short(), s.Time.Local().Format("2006-01-02 15:04:05"), s.Hostname, strings.Join(s.Paths, " "))
	if len(s.Tags) > 0 {
		line += "  [" + strings.Join(s.Tags, ", ") + "]"
	}
	return line
}
