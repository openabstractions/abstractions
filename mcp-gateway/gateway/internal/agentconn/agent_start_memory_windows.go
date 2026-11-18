package agentconn

// agentStartMemoryLimit is the limit a start applies on Windows: the one
// the person set, or zero for none.
func agentStartMemoryLimit(memory uint64) uint64 { return memory }
