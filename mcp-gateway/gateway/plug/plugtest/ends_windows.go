package plugtest

import (
	"os/exec"

	"github.com/openabstractions/abstraction-facade/go/supervision"
)

// endsWith puts this process, once, in supervision's job that ends its
// members with this process. A program this process starts afterwards is in
// the job, and so is every program it starts.
func endsWith(*exec.Cmd) error { return supervision.EndWithThisProcess() }
