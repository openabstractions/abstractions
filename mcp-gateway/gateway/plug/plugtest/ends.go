package plugtest

import "os/exec"

// endWithThisProcess makes cmd, and the programs it starts, end when this
// test process ends, also when it is killed. The contract calls it for every
// program it starts. Each system fills endsWith: Windows puts this process in
// a job that closes with it, Linux has the kernel signal the child when its
// parent ends, and other systems start a guard that kills its process group,
// which every started program joins, when this process ends.
func endWithThisProcess(cmd *exec.Cmd) error { return endsWith(cmd) }
