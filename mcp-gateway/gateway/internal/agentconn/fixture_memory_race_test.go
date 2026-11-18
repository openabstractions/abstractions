//go:build race

package agentconn

// fixtureAgentMemory is the job memory limit of a fixture agent process. A
// race-instrumented fixture commits shadow memory beyond the plain limit.
const fixtureAgentMemory = 2 << 30
