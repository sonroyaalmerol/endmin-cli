package backups

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/remote"
	"github.com/sonroyaalmerol/endmin-cli/internal/ops/command/shell"
	"github.com/sonroyaalmerol/endmin-cli/internal/secrets"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup"
	"github.com/sonroyaalmerol/endmin-cli/internal/storage/backup/filesystem"
)

// Setting is the setting that names the repository used when a call names
// none.
const Setting = "backup.repository"

const (
	passwordTries = 3
	// maxKept bounds a backup before a change, so that a step that deletes a
	// database's folder does not copy the database first.
	maxKept = 1 << 30
)

// Deps are what keeping files needs.
type Deps struct {
	Exec     *remote.Executor
	Vault    secrets.Vault
	Approver remote.Approver
	// Repository is the setting's value, read at every call; empty for the
	// default.
	Repository func() string
	// Default is the repository when none is set.
	Default string
	// Setting reads the settings of retention; nil uses the defaults.
	Setting func(key string) string
}

// The settings of retention, and their defaults.
const (
	SettingKeepAll   = "backup.keep_all"
	SettingKeepDaily = "backup.keep_daily"
	SettingMaxMB     = "backup.max_mb"

	defaultKeepAll   = 7 * 24 * time.Hour
	defaultKeepDaily = 30 * 24 * time.Hour
	defaultMaxMB     = 2048
)

// PolicyFrom reads the policy from settings; nil, empty or bad values are the
// defaults.
func PolicyFrom(setting func(string) string) backup.Policy {
	policy := backup.Policy{KeepAll: defaultKeepAll, KeepDaily: defaultKeepDaily, MaxBytes: defaultMaxMB << 20}
	if setting == nil {
		return policy
	}
	if d, err := time.ParseDuration(setting(SettingKeepAll)); err == nil && d >= 0 {
		policy.KeepAll = d
	}
	if d, err := time.ParseDuration(setting(SettingKeepDaily)); err == nil && d >= 0 {
		policy.KeepDaily = d
	}
	if mb, err := strconv.ParseUint(setting(SettingMaxMB), 10, 32); err == nil {
		policy.MaxBytes = mb << 20
	}
	return policy
}

// DefaultRepository is where backups go unless the setting names a place.
func DefaultRepository(agentDir string) string {
	if agentDir == "" {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, ".endmin-cli", "backups")
		}
		return filepath.Join(os.TempDir(), "endmin-backups")
	}
	return filepath.Join(agentDir, "backups")
}

// TidyLocal tidies the repository name names when it is a folder here that
// exists and has no password; others are left for when they are used.
func TidyLocal(ctx context.Context, name string, policy backup.Policy, now time.Time) (backup.Tidied, error) {
	if sftpForm.MatchString(name) || !filepath.IsAbs(name) {
		return backup.Tidied{}, nil
	}
	fsys := &filesystem.Local{}
	root := filepath.ToSlash(name)
	if exists, err := backup.Exists(fsys, root); err != nil || !exists {
		return backup.Tidied{}, err
	}
	repo, err := backup.Open(ctx, fsys, root, "")
	if errors.Is(err, backup.ErrPassword) {
		return backup.Tidied{}, nil
	}
	if err != nil {
		return backup.Tidied{}, err
	}
	done, err := repo.Tidy(ctx, policy, now)
	if errors.Is(err, backup.ErrBusy) {
		err = nil
	}
	return done, errors.Join(err, repo.Close())
}

// Keeper keeps files before the harness changes them, in a repository of its
// own. The repository has no password, as restic's --insecure-no-password
// makes them: the harness alone uses it, and a password it would keep next to
// the repository protects nothing. One that a person made with a password is
// opened with the password they type.
type Keeper struct {
	deps      Deps
	mu        sync.Mutex
	openFiles func(context.Context, remote.Target, bool) (place, error)
}

func NewKeeper(deps Deps) *Keeper { return &Keeper{deps: deps} }

// place is a folder on a file system, and how it is named.
type place struct {
	fs     filesystem.FS
	root   string
	name   string
	remote bool
	close  func() error
}

var (
	sftpForm   = regexp.MustCompile(`^sftp:([^:/]+):(.+)$`)
	notInNames = regexp.MustCompile(`[^A-Za-z0-9]+`)
)

func (k *Keeper) repositoryName(override string) string {
	name := strings.TrimSpace(override)
	if name == "" && k.deps.Repository != nil {
		name = strings.TrimSpace(k.deps.Repository())
	}
	if name == "" {
		name = k.deps.Default
	}
	return name
}

// repository opens the repository, and makes it the first time.
func (k *Keeper) repository(ctx context.Context, override string) (place, *backup.Repository, error) {
	at, err := k.open(ctx, k.repositoryName(override))
	if err != nil {
		return place{}, nil, err
	}
	repo, err := k.unlock(ctx, at)
	if err != nil {
		return place{}, nil, errors.Join(err, at.close())
	}
	return at, repo, nil
}

// open reaches a repository's folder.
func (k *Keeper) open(ctx context.Context, name string) (place, error) {
	if match := sftpForm.FindStringSubmatch(name); match != nil {
		target, err := remote.ParseTarget(match[1])
		if err != nil {
			return place{}, err
		}
		fsys, closer, err := k.connect(ctx, target, false)
		if err != nil {
			return place{}, err
		}
		return place{fs: fsys, root: match[2], name: name, remote: true, close: closer}, nil
	}
	if strings.HasPrefix(name, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return place{}, err
		}
		name = filepath.Join(home, strings.TrimPrefix(name, "~"))
	}
	if !filepath.IsAbs(name) {
		return place{}, fmt.Errorf("the repository %q is neither an absolute folder nor sftp:HOST:/folder", name)
	}
	return place{fs: &filesystem.Local{}, root: filepath.ToSlash(name), name: name, close: func() error { return nil }}, nil
}

// connect opens SFTP to a target, through sudo when elevated.
func (k *Keeper) connect(ctx context.Context, target remote.Target, elevated bool) (filesystem.FS, func() error, error) {
	if k.deps.Exec == nil {
		return nil, nil, errors.New("this session cannot reach other hosts")
	}
	stream, err := k.deps.Exec.SFTP(ctx, target, elevated)
	if err != nil {
		return nil, nil, err
	}
	client, err := sftp.NewClientPipe(stream.Out, stream.In)
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("%s offers no SFTP: %w", target, err), stream.Close())
	}
	local := &filesystem.Local{}
	files := &filesystem.SFTP{Client: client, Name: target.Host, OnWindows: local.Windows()}
	if target.Host == "" {
		files.Name = local.Host()
	} else if profile, err := k.deps.Exec.Profile(ctx, target); err == nil {
		files.OnWindows = profile.Dialect == remote.PowerShell
	}
	return files, func() error { return errors.Join(client.Close(), stream.Close()) }, nil
}

// files reaches the files of a target as its user, or as root.
func (k *Keeper) files(ctx context.Context, target remote.Target, elevated bool) (place, error) {
	// Windows has no sudo, and this machine's files need no SFTP there.
	if target.Host == "" && (!elevated || (&filesystem.Local{}).Windows()) {
		return place{fs: &filesystem.Local{}, name: "this machine", close: func() error { return nil }}, nil
	}
	fsys, closer, err := k.connect(ctx, target, elevated)
	if err != nil {
		return place{}, err
	}
	return place{fs: fsys, name: target.String(), remote: target.Host != "", close: closer}, nil
}

// secretName is the name in the vault of a repository's password.
func secretName(repo string) string {
	return "backup_password_" + strings.Trim(notInNames.ReplaceAllString(repo, "_"), "_")
}

// unlock opens a repository: without a password, or with the one the user
// types for a repository that has one; one that is not there yet is made.
func (k *Keeper) unlock(ctx context.Context, at place) (*backup.Repository, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	exists, err := backup.Exists(at.fs, at.root)
	if err != nil {
		return nil, err
	}
	if !exists {
		return backup.Init(ctx, at.fs, at.root, "")
	}
	repo, err := backup.Open(ctx, at.fs, at.root, "")
	if !errors.Is(err, backup.ErrPassword) {
		return repo, err
	}
	if k.deps.Vault == nil {
		return nil, fmt.Errorf("%s has a password, and nobody can type it here", at.name)
	}
	name := secretName(at.name)
	purpose := "the password of the backup repository " + at.name
	for try := range passwordTries {
		if try > 0 {
			k.deps.Vault.Forget(name)
			purpose = "that was not accepted; " + strings.TrimPrefix(purpose, "that was not accepted; ")
		}
		if err := k.deps.Vault.Ask(ctx, name, purpose); err != nil {
			return nil, fmt.Errorf("no password was given (%w); tell the user instead of retrying", err)
		}
		password, _ := k.deps.Vault.Value(name)
		repo, err := backup.Open(ctx, at.fs, at.root, password)
		if !errors.Is(err, backup.ErrPassword) {
			return repo, err
		}
	}
	k.deps.Vault.Forget(name)
	return nil, fmt.Errorf("the password was wrong %d times; tell the user instead of retrying", passwordTries)
}

// Kept is what was kept before a command ran.
type Kept struct {
	Target   remote.Target
	Elevated bool
	// Snapshot holds the files that were there; empty when none were.
	Snapshot string
	Paths    []string
	// Absent are the paths that were not there, which the command may make.
	Absent []string
	// Folders are folders whose own mode or owner the command changes; what
	// they hold is not kept, as the command does not change it.
	Folders []Folder
	// Unknown are the parts of the command whose files are only known while
	// it runs, and so were not kept.
	Unknown []string
	// Skipped are files that could not be read, or were too large.
	Skipped []string
}

// Folder is a folder's own mode and owner as they were.
type Folder struct {
	Path     string
	Mode     fs.FileMode
	UID, GID uint32
}

// HasRollbackFiles says whether a rollback has anything to put back.
func (k Kept) HasRollbackFiles() bool {
	return k.Snapshot != "" || len(k.Absent) > 0 || len(k.Folders) > 0
}

func (k Kept) String() string {
	var parts []string
	if k.Snapshot != "" {
		parts = append(parts, "backup "+k.Snapshot[:8]+" keeps "+strings.Join(k.Paths, ", "))
	}
	if len(k.Folders) > 0 {
		folders := make([]string, len(k.Folders))
		for i, f := range k.Folders {
			folders[i] = f.Path
		}
		parts = append(parts, "mode and owner of "+strings.Join(folders, ", "))
	}
	if len(k.Absent) > 0 {
		parts = append(parts, "new: "+strings.Join(k.Absent, ", "))
	}
	if len(k.Skipped) > 0 {
		parts = append(parts, fmt.Sprintf("%d files not kept", len(k.Skipped)))
	}
	if len(k.Unknown) > 0 {
		parts = append(parts, "not known before it runs, so not kept: "+strings.Join(k.Unknown, "; "))
	}
	return strings.Join(parts, "; ")
}

// Keep backs up, on target, the files that command is about to change. An
// error means files it changes could not be kept. progress, if not nil,
// hears how far the backup is.
func (k *Keeper) Keep(ctx context.Context, target remote.Target, dialect remote.Dialect, command, label string, progress func(string)) (kept Kept, err error) {
	kept = Kept{Target: target}
	changes, unknown, err := shell.Changes(shell.Dialect(dialect), command, shell.Where{})
	if err != nil {
		return kept, fmt.Errorf("the command cannot be read, so what it changes is not known: %w", err)
	}
	kept.Unknown = unknown
	if len(changes) == 0 {
		return kept, nil
	}
	for _, change := range changes {
		kept.Elevated = kept.Elevated || change.Elevated
	}
	files := k.files
	if k.openFiles != nil {
		files = k.openFiles
	}
	on, err := files(ctx, target, kept.Elevated)
	if err != nil {
		return kept, err
	}
	defer func() {
		if closeErr := on.close(); closeErr != nil {
			if err == nil {
				kept.Skipped = append(kept.Skipped, closeErr.Error())
			} else {
				err = errors.Join(err, closeErr)
			}
		}
	}()
	for _, change := range changes {
		switch info, err := on.fs.Lstat(change.Path); {
		case err == nil && change.Own && info.IsDir():
			owner := on.fs.Owner(info)
			kept.Folders = append(kept.Folders, Folder{Path: change.Path, Mode: info.Mode(), UID: owner.UID, GID: owner.GID})
		case err == nil:
			kept.Paths = append(kept.Paths, change.Path)
		case errors.Is(err, fs.ErrNotExist):
			kept.Absent = append(kept.Absent, change.Path)
		default:
			return kept, fmt.Errorf("%s: %w", change.Path, err)
		}
	}
	if len(kept.Paths) == 0 {
		return kept, nil
	}
	at, repo, err := k.repository(ctx, "")
	if err != nil {
		return kept, err
	}
	defer func() { err = errors.Join(err, repo.Close(), at.close()) }()
	k.mu.Lock()
	defer k.mu.Unlock()
	result, err := repo.Backup(ctx, on.fs, backup.Options{Paths: kept.Paths, Tags: []string{"endmin", label}, MaxBytes: maxKept, Progress: progress})
	if err != nil {
		return kept, err
	}
	kept.Snapshot, kept.Skipped = result.Snapshot.ID.String(), result.Skipped
	// Every backup may let an older one go; the repository never only grows.
	if _, err := repo.Tidy(ctx, PolicyFrom(k.deps.Setting), time.Now()); err != nil && !errors.Is(err, backup.ErrBusy) {
		kept.Skipped = append(kept.Skipped, "tidying the backups: "+err.Error())
	}
	return kept, nil
}

// Restore puts back what Keep kept: the files as they were, and none where
// there was none. Only files and links that the command made are removed;
// a folder it made stays.
func (k *Keeper) Restore(ctx context.Context, kept Kept) (err error) {
	on, err := k.files(ctx, kept.Target, kept.Elevated)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, on.close()) }()
	if kept.Snapshot != "" {
		at, repo, err := k.repository(ctx, "")
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, repo.Close(), at.close()) }()
		snap, err := repo.FindSnapshot(ctx, kept.Snapshot, "")
		if err != nil {
			return err
		}
		if _, err := repo.Restore(ctx, snap, on.fs, backup.RestoreOptions{InPlace: true, Overwrite: true}); err != nil {
			return err
		}
	}
	for _, folder := range kept.Folders {
		if err := restoreFolder(on.fs, folder); err != nil {
			return fmt.Errorf("%s: %w", folder.Path, err)
		}
	}
	for _, absent := range kept.Absent {
		info, err := on.fs.Lstat(absent)
		if errors.Is(err, fs.ErrNotExist) || err == nil && info.IsDir() {
			continue
		}
		if err == nil {
			err = on.fs.Remove(absent)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", absent, err)
		}
	}
	return nil
}

func restoreFolder(fsys filesystem.FS, folder Folder) error {
	info, err := fsys.Lstat(folder.Path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("the original folder was replaced")
	}
	if owner := fsys.Owner(info); !fsys.Windows() && (owner.UID != folder.UID || owner.GID != folder.GID) {
		if err := fsys.Lchown(folder.Path, int(folder.UID), int(folder.GID)); err != nil {
			return err
		}
	}
	return fsys.Chmod(folder.Path, folder.Mode)
}
