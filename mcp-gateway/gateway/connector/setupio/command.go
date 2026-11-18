package setupio

import (
	"context"
	public "github.com/openabstractions/abstractions/mcp-gateway/gateway/setupio"
	"os"
	"os/exec"

	"github.com/openabstractions/abstraction-facade/go-core/childproc"
	"time"
)

type (
	CLIResult = public.CLIResult
	Output    = public.Output
)

func RunClaude(ctx context.Context, executable, project string, args []string) ([]byte, error) {
	cmd := childproc.Hidden(exec.CommandContext(ctx, executable, args...))
	cmd.Dir = project
	// Documented vendor controls apply only to these configuration subprocesses.
	// They request no updates, nonessential traffic or cloud MCP discovery;
	// normal interactive Claude settings and profiles are left unchanged.
	cmd.Env = append(os.Environ(), "DISABLE_UPDATES=1", "DISABLE_TELEMETRY=1",
		"DISABLE_ERROR_REPORTING=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
		"ENABLE_CLAUDEAI_MCP_SERVERS=false")
	cmd.WaitDelay = time.Second
	var output Output
	cmd.Stdout = &output
	cmd.Stderr = &output
	err := cmd.Run()
	return output.Bytes(), err
}
