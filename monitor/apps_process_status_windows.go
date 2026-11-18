//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/windows"
)

// observeAppsProcesses reports display-only status for exact registered
// executables in the authenticated Panel account and logon session.
// The snapshot's image name narrows the scan. Only file identity can match.
func observeAppsProcesses(ctx context.Context, account string, programs []string) (map[string]bool, error) {
	self, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	if self.User.Sid.String() != account {
		return nil, errors.New("the runtime caller does not match the Panel account")
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(uint32(os.Getpid()), &session); err != nil {
		return nil, err
	}
	options := fileid.Options{Links: fileid.FollowLocalLinks}
	targets := make(map[string]fileid.FileID)
	possible := make(map[string]bool)
	for _, program := range programs {
		if !identity.ValidSubjectProgram(program) || !filepath.IsAbs(program) || !strings.EqualFold(filepath.Ext(program), ".exe") {
			continue
		}
		id, err := fileid.Resolve(ctx, fileid.Self, program, options)
		if err == nil && !id.IsDir() {
			targets[program] = id
			possible[appImageBasename(program)] = true
			possible[appImageBasename(id.Path())] = true
		}
	}
	if len(targets) == 0 {
		return nil, ctx.Err()
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(snapshot)
	seen, uncertain := make(map[string]bool), make(map[string]bool)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := appImageBasename(windows.UTF16ToString(entry.ExeFile[:]))
		if !possible[name] {
			continue
		}
		image, err := readAppsProcessImage(ctx, entry.ProcessID, self.User.Sid, session)
		if err != nil {
			uncertain[name] = true
		} else if !image.IsZero() {
			seen[image.Key()] = true
		}
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	states := make(map[string]bool, len(targets))
	for program, id := range targets {
		current, err := fileid.Resolve(ctx, fileid.Self, program, options)
		if err != nil || !current.Equal(id) {
			continue
		}
		if seen[id.Key()] || (!uncertain[appImageBasename(program)] && !uncertain[appImageBasename(id.Path())]) {
			states[program] = seen[id.Key()]
		}
	}
	return states, ctx.Err()
}

func appImageBasename(path string) string { return identity.PathNameKey(filepath.Base(path)) }

func readAppsProcessImage(ctx context.Context, pid uint32, sid *windows.SID, session uint32) (fileid.FileID, error) {
	var otherSession uint32
	if err := windows.ProcessIdToSessionId(pid, &otherSession); err != nil || otherSession != session {
		return fileid.FileID{}, err
	}
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return fileid.FileID{}, nil // The process exited after the snapshot.
	}
	if err != nil {
		return fileid.FileID{}, err
	}
	defer windows.CloseHandle(process)
	if err := windows.ProcessIdToSessionId(pid, &otherSession); err != nil || otherSession != session {
		return fileid.FileID{}, err
	}
	var token windows.Token
	if err := windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token); err != nil {
		return fileid.FileID{}, err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil || !windows.EqualSid(sid, user.User.Sid) {
		return fileid.FileID{}, err
	}
	var path [windows.MAX_LONG_PATH]uint16
	size := uint32(len(path))
	if err := windows.QueryFullProcessImageName(process, 0, &path[0], &size); err != nil {
		return fileid.FileID{}, err
	}
	image, err := fileid.Resolve(ctx, fileid.Self, windows.UTF16ToString(path[:size]), fileid.Options{Links: fileid.FollowLocalLinks})
	if err != nil {
		return fileid.FileID{}, err
	}
	state, err := windows.WaitForSingleObject(process, 0)
	if err != nil || state != uint32(windows.WAIT_TIMEOUT) {
		return fileid.FileID{}, err
	}
	return image, nil
}
