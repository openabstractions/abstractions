package plug

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// AccountProcess is one process of this account as AccountProcessRunning
// reads it. Exe is its program path with a trailing " (deleted)" removed,
// or "" with ExeErr when the path does not read. Comm is the kernel's first
// 15 bytes of its name, or "" with CommErr when the name does not read.
// Cmdline reads its arguments.
type AccountProcess struct {
	Exe     string
	ExeErr  error
	Comm    string
	CommErr error
	Cmdline func() ([]string, error)
}

// AccountProcessRunning reports whether match accepts a process of this
// account. A match error makes that process unknown: the answer is then
// ErrUnavailable unless another process matches. "Not running" means no
// process of this account can be the program.
func AccountProcessRunning(ctx context.Context, match func(AccountProcess) (bool, error)) (bool, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, ErrUnavailable
	}
	uid := uint32(os.Getuid())
	unknown := false
	for _, e := range entries {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		dir := filepath.Join("/proc", e.Name())
		info, err := os.Stat(dir)
		if err != nil {
			continue
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			continue
		}
		p := AccountProcess{Cmdline: func() ([]string, error) {
			raw, err := os.ReadFile(filepath.Join(dir, "cmdline"))
			if err != nil {
				return nil, err
			}
			return strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"), nil
		}}
		if exe, err := os.Readlink(filepath.Join(dir, "exe")); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue // the process ended
			}
			p.ExeErr = err
		} else {
			p.Exe = filepath.Clean(strings.TrimSuffix(exe, " (deleted)"))
		}
		if comm, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
			p.Comm = strings.TrimSpace(string(comm))
		} else if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			continue // the process ended
		} else {
			p.CommErr = err
		}
		ok, err := match(p)
		if ok {
			return true, nil
		}
		if err != nil {
			unknown = true
		}
	}
	if unknown {
		return false, ErrUnavailable
	}
	return false, nil
}

// ProgramRunning reports whether a process of this account runs program, an
// absolute path, matched by the process's program path with links resolved.
// A process whose path does not read, and whose name could be the program's
// or does not read, makes the answer unknown.
func ProgramRunning(ctx context.Context, program string) (bool, error) {
	if !filepath.IsAbs(program) {
		return false, ErrUnavailable
	}
	want, err := filepath.EvalSymlinks(program)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, ErrUnavailable
	}
	return AccountProcessRunning(ctx, func(p AccountProcess) (bool, error) {
		if p.ExeErr != nil {
			if p.CommErr != nil || CommCouldBe(p.Comm, program, want) {
				return false, p.ExeErr
			}
			return false, nil
		}
		return p.Exe == want, nil
	})
}

// CommCouldBe reports whether comm, the kernel's first 15 bytes of a
// process's name, matches the file name of any of paths.
func CommCouldBe(comm string, paths ...string) bool {
	for _, p := range paths {
		name := filepath.Base(p)
		if len(name) > 15 {
			name = name[:15]
		}
		if comm == name {
			return true
		}
	}
	return false
}
