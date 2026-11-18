package plug

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"path/filepath"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway"
)

// ReplyTools are the plug's tools a woken reply-only turn may call: waiting
// for, reading and replying to the chat's messages. A Host's TurnCommand
// allows these and no others.
func ReplyTools() []string {
	return gateway.MessagesReplyToolNames()
}

// StartsPlug reports whether an entry's command starts this plug: the plug's
// own program file, or a program of the same name, or the earlier gateway
// openabstractions-mcp, in one of the folders OpenAbstractions installs its
// programs in. Any other command belongs to the person.
func StartsPlug(command, plugFile string, own []string) bool {
	if command == "" {
		return false
	}
	if SameProgram(command, plugFile) {
		return true
	}
	if !InFolders(command, own) {
		return false
	}
	base := filepath.Base(command)
	return identity.SamePathName(base, filepath.Base(plugFile)) ||
		identity.SamePathName(base, "openabstractions-mcp") || identity.SamePathName(base, "openabstractions-mcp.exe")
}

// RunProgram runs program with args through RunCommand and returns its exit
// code and output. A program that ran and exited with a code other than 0
// is a Result; an error is a program that did not run.
func RunProgram(ctx context.Context, program string, args ...string) (Result, error) {
	var out, diag bytes.Buffer
	err := RunCommand(ctx, Command{Program: program, Args: args}, nil, &out, &diag)
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return Result{Code: exit.ExitCode(), Output: out.Bytes(), Errors: diag.Bytes()}, nil
	}
	if err != nil {
		return Result{}, err
	}
	return Result{Output: out.Bytes(), Errors: diag.Bytes()}, nil
}
