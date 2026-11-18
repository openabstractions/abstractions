//go:build windows

package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/listen"
	"golang.org/x/sys/windows"
)

// pinBoxOwnRightsProcess takes a non-waiting observation of the resolved
// Rights pipe's actual server. All requests still use the FrameClient's
// original trust, narrowed to the observed kernel process occurrence.
func pinBoxOwnRightsProcess(ctx context.Context, transport listen.FrameClient) (listen.FrameClient, error) {
	if err := ctx.Err(); err != nil {
		return listen.FrameClient{}, err
	}
	const localPipe = `\\.\pipe\`
	if transport.Server == nil || transport.Dialer != nil || len(transport.Endpoint) <= len(localPipe) || !strings.HasPrefix(transport.Endpoint, localPipe) {
		return listen.FrameClient{}, listen.ErrServerUntrusted
	}
	expected := *transport.Server
	if expected.Principal.Kind != "windows" || expected.Principal.SID == "" || !filepath.IsAbs(expected.Program) {
		return listen.FrameClient{}, listen.ErrServerUntrusted
	}
	name, err := windows.UTF16PtrFromString(transport.Endpoint)
	if err != nil {
		return listen.FrameClient{}, err
	}
	// This probe sends no frames. Use the same identification-only client
	// authority as listen and omit file-append/pipe-instance creation access.
	const access = windows.FILE_GENERIC_READ | (windows.FILE_GENERIC_WRITE &^ windows.FILE_APPEND_DATA)
	const flags = windows.SECURITY_SQOS_PRESENT | windows.SECURITY_IDENTIFICATION | windows.FILE_FLAG_OVERLAPPED
	pipe, err := windows.CreateFile(name, access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return listen.FrameClient{}, err
	}
	connected := time.Now()
	defer windows.CloseHandle(pipe)
	if err := ctx.Err(); err != nil {
		return listen.FrameClient{}, err
	}
	binding, err := identity.BindServer(identity.Handle(pipe), &identity.Options{ConnectedAt: connected, SkipCodeSignature: true})
	if err != nil {
		return listen.FrameClient{}, errors.Join(listen.ErrServerUntrusted, err)
	}
	defer binding.Close()
	peer, err := binding.Peer()
	if err != nil {
		return listen.FrameClient{}, errors.Join(listen.ErrServerUntrusted, err)
	}
	user, userErr := peer.User.AtLeast(identity.ProofBound)
	program, pathErr := peer.Path.AtLeast(identity.ProofBound)
	process, processErr := peer.Process.AtLeast(identity.ProofKernel)
	if userErr != nil || pathErr != nil || processErr != nil || user.Kind != expected.Principal.Kind || user.SID != expected.Principal.SID ||
		!identity.SameSubjectProgram(program, expected.Program) || process.PID <= 0 || process.Recycled || process.StartTime.IsZero() {
		return listen.FrameClient{}, listen.ErrServerUntrusted
	}
	if prior := expected.Process; prior != nil && (prior.PID != process.PID || !prior.StartTime.Equal(process.StartTime)) {
		return listen.FrameClient{}, listen.ErrServerUntrusted
	}
	if alive, err := binding.Alive(); err != nil || !alive {
		return listen.FrameClient{}, errors.Join(listen.ErrServerUntrusted, err)
	}
	if err := ctx.Err(); err != nil {
		return listen.FrameClient{}, err
	}
	expected.Process = &process
	transport.Server = &expected
	return transport, nil
}
