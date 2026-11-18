package releases

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// placedCopyRunning reports whether a process of this account runs the file
// at path, or ran the file that last had its name.
func placedCopyRunning(ctx context.Context, path string) (bool, error) {
	_, running, err := CopyExits(ctx, path)
	return running, err
}

// CopyExits reports whether a process of this account runs the file at path,
// compared by device and inode through /proc/<pid>/exe, or runs a removed
// file that had path's name, and when one does, a channel closed once every
// such process has ended, waited on through a pidfd. A process whose program
// cannot be read is another account's and does not count. A process that
// cannot be waited on makes exited nil: the caller learns of its end at its
// next own check. The wait ends with ctx; when ctx ends first, or the wait
// fails, exited stays open, since whether the processes ended is unknown.
func CopyExits(ctx context.Context, path string) (exited <-chan struct{}, running bool, err error) {
	path = filepath.Clean(path)
	var want unix.Stat_t
	present := unix.Stat(path, &want) == nil
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, false, err
	}
	self := os.Getuid()
	var fds []int
	release := func() {
		for _, fd := range fds {
			_ = unix.Close(fd)
		}
	}
	unwaitable := false
	for _, e := range entries {
		if ctx.Err() != nil {
			release()
			return nil, false, ctx.Err()
		}
		pid, perr := strconv.Atoi(e.Name())
		if perr != nil || pid == os.Getpid() {
			continue
		}
		var owner unix.Stat_t
		if unix.Stat("/proc/"+e.Name(), &owner) != nil || int(owner.Uid) != self {
			continue
		}
		exe := "/proc/" + e.Name() + "/exe"
		var runs unix.Stat_t
		match := present && unix.Stat(exe, &runs) == nil && runs.Dev == want.Dev && runs.Ino == want.Ino
		if !match {
			link, lerr := os.Readlink(exe)
			match = lerr == nil && strings.HasSuffix(link, " (deleted)") && strings.TrimSuffix(link, " (deleted)") == path
		}
		if !match {
			continue
		}
		running = true
		fd, ferr := unix.PidfdOpen(pid, 0)
		if ferr != nil {
			if errors.Is(ferr, unix.ESRCH) {
				continue
			}
			unwaitable = true
			continue
		}
		fds = append(fds, fd)
	}
	if !running {
		return nil, false, nil
	}
	if unwaitable || len(fds) == 0 {
		release()
		return nil, true, nil
	}
	// The wait ends with ctx: closing the pipe's write end wakes the poll.
	var wake [2]int
	if err := unix.Pipe2(wake[:], unix.O_CLOEXEC|unix.O_NONBLOCK); err != nil {
		release()
		return nil, true, nil
	}
	fds = append(fds, wake[0])
	stop := context.AfterFunc(ctx, func() { _ = unix.Close(wake[1]) })
	done := make(chan struct{})
	go func() {
		if copyExitsEnded != nil {
			defer copyExitsEnded()
		}
		defer release()
		defer func() {
			if stop() {
				_ = unix.Close(wake[1])
			}
		}()
		processes := len(fds) - 1
		polls := make([]unix.PollFd, len(fds))
		for i, fd := range fds {
			polls[i] = unix.PollFd{Fd: int32(fd), Events: unix.POLLIN}
		}
		for remaining := processes; remaining > 0; {
			if _, err := pollProcesses(polls); err != nil {
				if errors.Is(err, unix.EINTR) {
					continue
				}
				// Whether the processes ended is unknown: exited stays open.
				return
			}
			if polls[processes].Revents != 0 {
				return
			}
			remaining = 0
			for i := range polls[:processes] {
				if polls[i].Revents != 0 {
					polls[i].Fd = -1
				}
				if polls[i].Fd >= 0 {
					remaining++
				}
			}
		}
		close(done)
	}()
	return done, true, nil
}

// pollProcesses is unix.Poll with no time limit; tests replace it.
var pollProcesses = func(fds []unix.PollFd) (int, error) { return unix.Poll(fds, -1) }

// copyExitsEnded, when a test sets it, runs when a wait ends.
var copyExitsEnded func()
