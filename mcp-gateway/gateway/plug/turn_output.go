package plug

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"os"
)

// turnOutput is a turn's standard output as Command.Succeeded reads it: an
// operating-system pipe whose write end the program holds. The turn ends
// when its own process has exited, even while a program it started still
// holds the pipe. After that exit the plug writes an end mark into the
// pipe; the mark follows every byte the program wrote, and the reader ends
// at it. The mark is random per turn, so no program can write it.
type turnOutput struct {
	r, w    *os.File
	mark    []byte
	pending []byte
	buf     []byte
	ended   bool
	// closed is the pipe's read error: no more bytes come.
	closed bool
	answer chan error
}

func newTurnOutput() (*turnOutput, error) {
	mark := make([]byte, 32)
	if _, err := rand.Read(mark); err != nil {
		return nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	return &turnOutput{r: r, w: w, mark: mark, answer: make(chan error, 1)}, nil
}

// read hands the output to succeeded, sends its answer, then reads and
// drops the rest up to the end mark so the program never waits on a full
// pipe. A program the turn started may still hold the pipe after the mark;
// its output is read and dropped until it closes the pipe, so it never
// writes into a closed one. Then the read end closes.
func (o *turnOutput) read(ctx context.Context, succeeded func(context.Context, io.Reader) error) {
	err := succeeded(ctx, o)
	o.answer <- err
	_, _ = io.Copy(io.Discard, o)
	if !o.closed {
		_, _ = io.Copy(io.Discard, o.r)
	}
	_ = o.r.Close()
}

// exited marks the end of the program's output after its process has
// exited and returns Succeeded's answer. The answer comes when Succeeded
// has read a complete result, or when it reached the end mark.
func (o *turnOutput) exited() error {
	_, _ = o.w.Write(o.mark)
	_ = o.w.Close()
	return <-o.answer
}

// abandon closes both ends of a turn that never started.
func (o *turnOutput) abandon() {
	_ = o.w.Close()
	_ = o.r.Close()
}

// Read returns the program's output up to the end mark, then io.EOF.
func (o *turnOutput) Read(p []byte) (int, error) {
	for {
		if !o.ended {
			if i := bytes.Index(o.pending, o.mark); i >= 0 {
				o.pending, o.ended = o.pending[:i], true
			}
		}
		ready := len(o.pending)
		if !o.ended {
			ready -= markPrefixAtEnd(o.pending, o.mark)
		}
		if ready > 0 {
			n := copy(p, o.pending[:ready])
			o.pending = o.pending[n:]
			return n, nil
		}
		if o.ended {
			return 0, io.EOF
		}
		if o.closed {
			// The pipe closed before the mark: what came is the whole output.
			o.ended = true
			continue
		}
		if o.buf == nil {
			o.buf = make([]byte, 64<<10)
		}
		n, err := o.r.Read(o.buf)
		o.pending = append(o.pending, o.buf[:n]...)
		if err != nil {
			o.closed = true
		}
	}
}

// markPrefixAtEnd is the length of the longest start of mark, shorter than
// mark, that data ends with.
func markPrefixAtEnd(data, mark []byte) int {
	for k := min(len(mark)-1, len(data)); k > 0; k-- {
		if bytes.HasSuffix(data, mark[:k]) {
			return k
		}
	}
	return 0
}
