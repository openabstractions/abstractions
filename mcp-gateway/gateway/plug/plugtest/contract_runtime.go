package plugtest

import (
	"bufio"
	"context"
	"errors"
	"fmt"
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
	// LogKeep is the lowest level of records the runtime keeps on disk
	// (--log-keep); empty keeps the runtime's default.
	LogKeep string
}

var endpointLine = regexp.MustCompile(`^\s*ABSTRACTION_RUNTIME_ENDPOINT=(.+)$`)

// StartRuntime starts s's isolated runtime and returns its process and the
// endpoint it printed. It waits for the endpoint until ctx ends, or until
// the runtime ends first, which it reports with the exit status and the
// last lines of the runtime's standard error. The process outlives ctx and
// the caller stops it; it ends with this process at the latest.
func StartRuntime(ctx context.Context, s RuntimeStart) (*exec.Cmd, string, error) {
	args := []string{"serve", "runtime", "--isolated", s.Isolated, "--state-dir", s.StateDir, "--operator-program", s.Operator}
	if s.LogKeep != "" {
		args = append(args, "--log-keep", s.LogKeep)
	}
	cmd := exec.Command(s.Program, args...)
	// The runtime and every program it starts take the endpoint it prints,
	// never one this process carries.
	cmd.Env = append(environWithoutEndpoint(), s.Env...)
	if s.Prepare != nil {
		s.Prepare(cmd)
	}
	if err := endWithThisProcess(cmd); err != nil {
		return nil, "", err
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
	// ended receives the last lines of standard error once it closes.
	ended := make(chan []string, 1)
	go func() {
		var last []string
		scan := bufio.NewScanner(errPipe)
		scan.Buffer(make([]byte, 64<<10), 1<<20)
		for scan.Scan() {
			line := scan.Text()
			if s.Stderr != nil {
				_, _ = io.WriteString(s.Stderr, line+"\n")
			}
			if last = append(last, line); len(last) > runtimeEndLines {
				last = last[1:]
			}
			if m := endpointLine.FindStringSubmatch(line); m != nil {
				select {
				case found <- strings.TrimSpace(m[1]):
				default:
				}
			}
		}
		ended <- last
	}()
	select {
	case endpoint := <-found:
		started.Store(endpoint, cmd)
		return cmd, endpoint, nil
	case last := <-ended:
		// A line printed just before the end still counts.
		select {
		case endpoint := <-found:
			started.Store(endpoint, cmd)
			return cmd, endpoint, nil
		default:
		}
		waitErr := cmd.Wait()
		return nil, "", fmt.Errorf("the runtime ended before it printed ABSTRACTION_RUNTIME_ENDPOINT (%v); its last lines:\n%s", exitOf(waitErr), strings.Join(last, "\n"))
	case <-ctx.Done():
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, "", errors.Join(errors.New("the runtime printed no ABSTRACTION_RUNTIME_ENDPOINT"), ctx.Err())
	}
}

// runtimeEndLines is how many of the runtime's last lines of standard error
// an early end reports.
const runtimeEndLines = 20

// exitOf names how a process ended.
func exitOf(err error) string {
	if err == nil {
		return "exit status 0"
	}
	return err.Error()
}

// environWithoutEndpoint is this process's environment without
// ABSTRACTION_RUNTIME_ENDPOINT, which a test process may set to an endpoint
// nothing serves.
func environWithoutEndpoint() []string {
	out := []string{}
	for _, v := range os.Environ() {
		name, _, _ := strings.Cut(strings.ToUpper(v), "=")
		if name != "ABSTRACTION_RUNTIME_ENDPOINT" {
			out = append(out, v)
		}
	}
	return out
}
