package backup

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// Policy says which snapshots stay.
type Policy struct {
	// KeepAll keeps every snapshot younger than this.
	KeepAll time.Duration
	// KeepDaily keeps, younger than this, the newest snapshot of each day of
	// each set of paths.
	KeepDaily time.Duration
	// MaxBytes bounds what the snapshots that stay hold together; zero is no
	// bound. The oldest go first, the first snapshot of a set of paths last,
	// and the newest of all never.
	MaxBytes uint64
}

// Tidied is what tidying did.
type Tidied struct {
	Forgotten, Packs, Repacked int
	Freed                      uint64
	// Kept is what the snapshots that stay hold.
	Kept uint64
}

func (t Tidied) String() string {
	return fmt.Sprintf("%d snapshots forgotten, %d packs removed and %d rewritten, %s freed, %s kept", t.Forgotten, t.Packs, t.Repacked, Size(t.Freed), Size(t.Kept))
}

// waste is how much of a repository may hold nothing that is needed before a
// tidy rewrites it without having forgotten anything.
const waste = 0.1

// Tidy forgets the snapshots that the policy lets go and removes what nothing
// needs any more. It holds the repository alone while it removes, and does
// nothing when another program uses it.
func (r *Repository) Tidy(ctx context.Context, policy Policy, now time.Time) (Tidied, error) {
	var done Tidied
	unlock, err := r.lockAlone(ctx)
	if err != nil {
		return done, err
	}
	defer unlock()
	r.removeLeftovers(now)
	packs, indexes, err := r.loadPacks(ctx)
	if err != nil {
		return done, err
	}
	snapshots, err := r.Snapshots(ctx)
	if err != nil {
		return done, err
	}
	sizes := map[ID]uint32{}
	for _, blobs := range packs {
		for _, blob := range blobs {
			sizes[blob.ID] = blob.Length
		}
	}
	reach := map[ID][]ID{}
	for _, s := range snapshots {
		if reach[s.ID], err = r.reachable(s); err != nil {
			return done, err
		}
	}
	keep := retain(snapshots, policy, now)
	used := func() map[ID]bool {
		set := map[ID]bool{}
		for _, s := range snapshots {
			if keep[s.ID] {
				for _, id := range reach[s.ID] {
					set[id] = true
				}
			}
		}
		return set
	}
	total := func(set map[ID]bool) (n uint64) {
		for id := range set {
			n += uint64(sizes[id])
		}
		return n
	}
	needed := used()
	if policy.MaxBytes > 0 {
		for _, s := range dropOrder(snapshots) {
			if total(needed) <= policy.MaxBytes {
				break
			}
			if keep[s.ID] {
				keep[s.ID] = false
				needed = used()
			}
		}
	}
	for _, s := range snapshots {
		if keep[s.ID] {
			continue
		}
		if err := r.fs.Remove(r.fileName(snapshotsDir, s.ID)); err != nil {
			return done, err
		}
		done.Forgotten++
	}
	done.Kept = total(needed)
	var stored uint64
	for _, size := range sizes {
		stored += uint64(size)
	}
	if done.Forgotten == 0 && float64(stored-min(stored, done.Kept)) <= waste*float64(stored) {
		return done, nil
	}
	err = r.prune(ctx, packs, indexes, needed, &done)
	return done, err
}

// series names the snapshots of the same paths on the same host.
func series(s Snapshot) string { return s.Hostname + "\x00" + strings.Join(s.Paths, "\x00") }

// retain applies the policy by time: the snapshots that stay.
func retain(snapshots []Snapshot, policy Policy, now time.Time) map[ID]bool {
	keep := map[ID]bool{}
	first := map[string]bool{}
	daily := map[string]bool{}
	for _, s := range snapshots {
		if !first[series(s)] {
			// The state before the harness first touched these files.
			first[series(s)], keep[s.ID] = true, true
		}
	}
	for _, s := range slices.Backward(snapshots) {
		age := now.Sub(s.Time)
		day := series(s) + s.Time.Local().Format("\x002006-01-02")
		switch {
		case age < policy.KeepAll:
			keep[s.ID] = true
		case age < policy.KeepDaily && !daily[day]:
			keep[s.ID] = true
		}
		daily[day] = true
	}
	if len(snapshots) > 0 {
		keep[snapshots[len(snapshots)-1].ID] = true
	}
	return keep
}

// dropOrder is the order in which snapshots go when there is too much: the
// oldest first, the first of each series after all others, the newest never.
func dropOrder(snapshots []Snapshot) []Snapshot {
	if len(snapshots) < 2 {
		return nil
	}
	first := map[string]bool{}
	var plain, firsts []Snapshot
	for _, s := range snapshots[:len(snapshots)-1] {
		if !first[series(s)] {
			first[series(s)] = true
			firsts = append(firsts, s)
			continue
		}
		plain = append(plain, s)
	}
	return append(plain, firsts...)
}

// reachable are the blobs a snapshot needs.
func (r *Repository) reachable(s Snapshot) ([]ID, error) {
	if s.Tree == nil {
		return nil, nil
	}
	var out []ID
	seen := map[ID]bool{}
	var walk func(tree ID) error
	walk = func(tree ID) error {
		if seen[tree] {
			return nil
		}
		seen[tree] = true
		out = append(out, tree)
		nodes, err := r.loadTree(tree)
		if err != nil {
			return err
		}
		for _, node := range nodes {
			for _, id := range node.Content {
				if !seen[id] {
					seen[id] = true
					out = append(out, id)
				}
			}
			if node.Subtree != nil {
				if err := walk(*node.Subtree); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return out, walk(*s.Tree)
}

// loadPacks reads every index file into the blobs of each pack, and loads the
// index.
func (r *Repository) loadPacks(ctx context.Context) (map[ID][]indexBlob, []ID, error) {
	if err := r.loadIndex(ctx); err != nil {
		return nil, nil, err
	}
	indexes, err := r.list(indexDir)
	if err != nil {
		return nil, nil, err
	}
	packs := map[ID][]indexBlob{}
	for _, id := range indexes {
		var file indexFile
		if err := r.loadJSON(indexDir, id, &file); err != nil {
			return nil, nil, err
		}
		for _, pack := range file.Packs {
			if _, known := packs[pack.ID]; !known {
				packs[pack.ID] = pack.Blobs
			}
		}
	}
	return packs, indexes, nil
}

// prune keeps the needed blobs and removes the rest: packs that hold nothing
// needed go, those that hold some are written anew with only that. The new
// index is written before anything is removed, so that a prune cut short
// leaves a repository that works.
func (r *Repository) prune(ctx context.Context, packs map[ID][]indexBlob, indexes []ID, needed map[ID]bool, done *Tidied) error {
	placed := map[ID]bool{}
	var whole []packedBlobs
	var gone []ID
	for _, pack := range slices.SortedFunc(maps.Keys(packs), func(a, b ID) int { return strings.Compare(a.String(), b.String()) }) {
		blobs := packs[pack]
		var keep []indexBlob
		for _, blob := range blobs {
			if needed[blob.ID] && !placed[blob.ID] {
				placed[blob.ID] = true
				keep = append(keep, blob)
			}
		}
		switch {
		case len(keep) == len(blobs):
			whole = append(whole, packedBlobs{ID: pack, Blobs: blobs})
			continue
		case len(keep) > 0:
			if err := r.repack(ctx, pack, keep); err != nil {
				return err
			}
			done.Repacked++
		default:
			done.Packs++
		}
		gone = append(gone, pack)
		for _, blob := range blobs {
			if !slices.ContainsFunc(keep, func(k indexBlob) bool { return k.ID == blob.ID && k.Offset == blob.Offset }) {
				done.Freed += uint64(blob.Length)
			}
		}
	}
	if err := r.flushPacks(ctx); err != nil {
		return err
	}
	r.mu.Lock()
	written := r.written
	r.written = nil
	r.mu.Unlock()
	if _, err := r.saveJSON(ctx, indexDir, indexFile{Supersedes: indexes, Packs: append(whole, written...)}); err != nil {
		return err
	}
	for _, id := range indexes {
		if err := r.fs.Remove(r.fileName(indexDir, id)); err != nil {
			return err
		}
	}
	// Packs that no index names were left by a backup cut short.
	stored, err := r.list(dataDir)
	if err != nil {
		return err
	}
	for _, id := range stored {
		if _, indexed := packs[id]; !indexed && !slices.Contains(gone, id) {
			gone = append(gone, id)
			done.Packs++
		}
	}
	var failed []error
	for _, id := range gone {
		if err := r.fs.Remove(r.fileName(dataDir, id)); err != nil {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// repack copies blobs of a pack, as they are sealed, into new packs.
func (r *Repository) repack(ctx context.Context, pack ID, blobs []indexBlob) error {
	data, err := r.read(r.fileName(dataDir, pack))
	if err != nil {
		return err
	}
	if hash(data) != pack {
		return fmt.Errorf("pack %s is damaged: its content does not match its name; run a check", pack.Short())
	}
	for _, blob := range blobs {
		if int(blob.Offset)+int(blob.Length) > len(data) {
			return fmt.Errorf("blob %s lies beyond the end of pack %s", blob.ID.Short(), pack.Short())
		}
		if err := r.addSealed(ctx, blob, data[blob.Offset:blob.Offset+blob.Length]); err != nil {
			return err
		}
	}
	return nil
}
