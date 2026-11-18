package plugtest

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
)

// RuntimeStart is one isolated OpenAbstractions runtime to start.
type RuntimeStart struct {
	// Program is the openabstractions program.
	Program string
	// Isolated names the isolated runtime; StateDir holds its state.
	Isolated, StateDir string
	// Operator is the one program the isolated runtime admits as its
	// operator and Panel.
	Operator string
	// Stdout and Stderr receive copies of the runtime's output; nil
	// discards it.
	Stdout, Stderr io.Writer
	// Env entries, NAME=value, are added to this process's environment
	// for the runtime and the programs it starts.
	Env []string
	// Prepare adjusts the command before it starts, such as hiding its
	// window. Nil leaves it as it is.
	Prepare func(*exec.Cmd)
}

var endpointLine = regexp.MustCompile(`^\s*ABSTRACTION_RUNTIME_ENDPOINT=(.+)$`)

// StartRuntime starts s's isolated runtime and returns its process and the
// endpoint it printed. It waits for the endpoint until ctx ends; the
// process outlives ctx and the caller stops it.
func StartRuntime(ctx context.Context, s RuntimeStart) (*exec.Cmd, string, error) {
	cmd := exec.Command(s.Program, "serve", "runtime", "--isolated", s.Isolated, "--state-dir", s.StateDir, "--operator-program", s.Operator)
	if len(s.Env) > 0 {
		cmd.Env = append(os.Environ(), s.Env...)
	}
	if s.Prepare != nil {
		s.Prepare(cmd)
	}
	cmd.Stdout = s.Stdout
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		return nil, "", err
	}
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	found := make(chan string, 1)
	go func() {
		scan := bufio.NewScanner(errPipe)
		scan.Buffer(make([]byte, 64<<10), 1<<20)
		for scan.Scan() {
			line := scan.Text()
			if s.Stderr != nil {
				_, _ = io.WriteString(s.Stderr, line+"\n")
			}
			if m := endpointLine.FindStringSubmatch(line); m != nil {
				select {
				case found <- strings.TrimSpace(m[1]):
				default:
				}
			}
		}
	}()
	select {
	case endpoint := <-found:
		return cmd, endpoint, nil
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, "", errors.Join(errors.New("the runtime printed no ABSTRACTION_RUNTIME_ENDPOINT"), ctx.Err())
	}
}
