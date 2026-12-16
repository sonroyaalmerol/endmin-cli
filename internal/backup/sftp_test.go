package backup_test

import (
	"io"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"

	"github.com/sonroyaalmerol/endmin-cli/internal/backup"
)

type pipe struct {
	io.Reader
	io.WriteCloser
}

// sftpFS serves this machine's files over SFTP in the test.
func sftpFS(t *testing.T) *backup.SFTP {
	t.Helper()
	toServer, fromClient := io.Pipe()
	toClient, fromServer := io.Pipe()
	server, err := sftp.NewServer(pipe{toServer, fromServer})
	if err != nil {
		t.Fatal(err)
	}
	var served sync.WaitGroup
	served.Go(func() {
		if err := server.Serve(); err != nil && err != io.EOF {
			t.Log(err)
		}
	})
	client, err := sftp.NewClientPipe(toClient, fromClient)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// The server goes first: the client waits until its replies end.
		if err := server.Close(); err != nil {
			t.Log(err)
		}
		if err := client.Close(); err != nil {
			t.Log(err)
		}
		served.Wait()
	})
	return &backup.SFTP{Client: client, Name: "remote"}
}

func TestBackupsWorkOverSFTP(t *testing.T) {
	ctx := t.Context()
	src, repoDir := tree(t), filepath.ToSlash(t.TempDir())+"/repo"
	remote := sftpFS(t)
	repo, err := backup.Init(ctx, remote, repoDir, password)
	if err != nil {
		t.Fatal(err)
	}
	result, err := repo.Backup(ctx, remote, backup.Options{Paths: []string{filepath.ToSlash(src)}})
	if err != nil || len(result.Skipped) > 0 || result.Snapshot.Hostname != "remote" {
		t.Fatalf("backup: %v %v %q", err, result.Skipped, result.Snapshot.Hostname)
	}
	again, err := repo.Backup(ctx, remote, backup.Options{Paths: []string{filepath.ToSlash(src)}})
	if err != nil || again.Snapshot.Summary.DataBlobs != 0 || again.Snapshot.Summary.FilesUnmodified != 5 {
		t.Fatalf("the second backup over SFTP read files again: %v %+v", err, again.Snapshot.Summary)
	}
	local, err := backup.Open(ctx, &backup.Local{}, repoDir, password)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.ToSlash(t.TempDir())
	if _, err := local.Restore(ctx, again.Snapshot, remote, backup.RestoreOptions{Target: target}); err != nil {
		t.Fatal(err)
	}
	sameTo(t, src, filepath.Join(filepath.FromSlash(target), src), time.Second)
}
