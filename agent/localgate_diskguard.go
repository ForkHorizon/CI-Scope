// Stops a gate command that fills the disk: a runaway test once wrote a 121 GB log into its checkout.
package agent

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Limits are variables so tests can shrink them. A job that grows its checkout past maxWorkspaceBytes, or leaves the
// disk with less than minFreeBytes, is killed and the checkout cleaned.
var (
	maxWorkspaceBytes int64 = 8 << 30
	minFreeBytes      int64 = 5 << 30
	diskGuardInterval       = 5 * time.Second
)

// diskOverrun says why a command must stop, or "" while it is within limits. dirs are the checkout and the command's
// own temporary folder, counted together against one limit.
func diskOverrun(dirs ...string) string {
	var used, largest int64
	var biggest string
	for _, dir := range dirs {
		bytes, file, size := directoryUsage(dir)
		used += bytes
		if size > largest {
			largest, biggest = size, file
		}
	}
	if used > maxWorkspaceBytes {
		return fmt.Sprintf("the checkout and its temp folder grew to %d GB (limit %d GB), largest file %s: a test or build is writing without bound",
			used>>30, maxWorkspaceBytes>>30, biggest)
	}
	var stat syscall.Statfs_t
	if syscall.Statfs(dirs[0], &stat) == nil {
		if free := int64(stat.Bavail) * int64(stat.Bsize); free < minFreeBytes {
			return fmt.Sprintf("only %d MB of disk is left (minimum %d MB)", free>>20, minFreeBytes>>20)
		}
	}
	return ""
}

// directoryBytes is the space the files under dir really take (allocated blocks, so a sparse file counts only what
// it has written and a hard link counts once), plus the name of the largest file for the error message.
func directoryBytes(dir string) (int64, string) {
	total, biggest, _ := directoryUsage(dir)
	return total, biggest
}

func directoryUsage(dir string) (int64, string, int64) {
	var total, largest int64
	var biggest string
	type fileID struct{ dev, ino uint64 }
	linked := map[fileID]bool{}
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil // a file that vanished mid-walk is not a problem
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			return nil
		}
		size := info.Size()
		if stat, ok := info.Sys().(*syscall.Stat_t); ok {
			size = stat.Blocks * 512
			if stat.Nlink > 1 {
				id := fileID{uint64(stat.Dev), stat.Ino}
				if linked[id] {
					return nil
				}
				linked[id] = true
			}
		}
		total += size
		if size > largest {
			largest, biggest = size, strings.TrimPrefix(path, dir+"/")
		}
		return nil
	})
	return total, biggest, largest
}

// guardDisk watches dirs while command runs and kills its process group on an overrun. It returns the reason (or "")
// once stop is closed. It begins when held is closed; nil means at once.
func guardDisk(command *exec.Cmd, stop, held <-chan struct{}, dirs ...string) <-chan string {
	result := make(chan string, 1)
	go func() {
		if held != nil {
			select {
			case <-stop:
				result <- ""
				return
			case <-held:
			}
		}
		ticker := time.NewTicker(diskGuardInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				result <- ""
				return
			case <-ticker.C:
				if reason := diskOverrun(dirs...); reason != "" {
					_ = stopGroup(command.Process.Pid)
					result <- reason
					return
				}
			}
		}
	}()
	return result
}

// jobTempPrefix names the per-command temporary folders, so a later agent start can find what a crash left behind.
const jobTempPrefix = "ci-scope-job-"

// jobTempRoot holds them. It is /tmp and not the per-user temp folder: that path is 49 characters on macOS, which
// pushes a unix socket a test makes in its temp folder past the 104-byte limit (bind: invalid argument).
var jobTempRoot = "/tmp"

// staleJobTemp is the age past which a job temp folder cannot belong to a live command, even one of another agent
// started with a different state root on this Mac.
var staleJobTemp = 24 * time.Hour

// removeTree deletes dir even where a tool left it read-only (the Go module cache, for one, is 0444).
func removeTree(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	if err := os.RemoveAll(dir); err != nil {
		log.Printf("could not remove %s: %v", dir, err)
	}
}

// SweepJobTemp removes the temporary folders crashed commands left behind. A younger folder may still be in use by a
// second agent on this Mac (one with its own state root takes its own owner.lock), so it is left alone.
func SweepJobTemp() {
	stale, _ := filepath.Glob(filepath.Join(jobTempRoot, jobTempPrefix+"*"))
	for _, dir := range stale {
		if info, err := os.Lstat(dir); err == nil && info.IsDir() && time.Since(info.ModTime()) > staleJobTemp {
			removeTree(dir)
		}
	}
}

// trimCaches drops the kept build caches once the cleaned checkout passes half the disk guard's limit, so a cargo
// target/ that only ever grows cannot get a healthy job killed by the guard. That run builds from scratch.
func trimCaches(ctx context.Context, run commandRunner, dir string) error {
	if used, _ := directoryBytes(dir); used <= maxWorkspaceBytes/2 {
		return nil
	}
	_, err := run(ctx, dir, "git", "clean", "-ffdxq")
	return err
}
