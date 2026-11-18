package plugtest

import (
	"bytes"
	"errors"
	"testing"
)

type refusingWriter struct{}

func (refusingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestStartedOutputIsKeptWhenTheOriginalRefuses(t *testing.T) {
	var file bytes.Buffer
	out := keptOutput{file: &file, original: refusingWriter{}}
	for _, line := range []string{"agent plug turn started\n", "agent plug turn ended\n"} {
		if n, err := out.Write([]byte(line)); n != len(line) || err != nil {
			t.Fatalf("write %q: %d %v", line, n, err)
		}
	}
	if got := file.String(); got != "agent plug turn started\nagent plug turn ended\n" {
		t.Fatalf("kept %q", got)
	}
}
