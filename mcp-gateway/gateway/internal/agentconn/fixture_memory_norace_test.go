//go:build !race

package agentconn

// fixtureAgentMemory is the job memory limit of a fixture agent process.
const fixtureAgentMemory = 256 << 20
