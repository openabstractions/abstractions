package plugtest

import (
	"fmt"
	"strings"
	"testing"
)

// refusedTB records what TestPerson reports instead of failing the test.
type refusedTB struct {
	*testing.T
	fatal string
}

func (r *refusedTB) Fatalf(format string, args ...any) { r.fatal = fmt.Sprintf(format, args...) }

func TestTestPersonRefusesARuntimeThisTestDidNotStart(t *testing.T) {
	for _, endpoint := range []string{`\\.\pipe\openabstractions-user-S-1-5-21-1-2-3-1001-runtime-v1`, "/run/user/1000/openabstractions-user-runtime-v1.sock", ""} {
		r := &refusedTB{T: t}
		TestPerson(r, endpoint, Question{Kind: "inventory.read", App: "Node.js JavaScript Runtime", Answer: "allow"})
		if !strings.Contains(r.fatal, "answers only on a runtime this test started") {
			t.Fatalf("%q: TestPerson did not refuse: %q", endpoint, r.fatal)
		}
	}
}
