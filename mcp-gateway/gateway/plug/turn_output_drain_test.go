package plug

import (
	"bytes"
	"context"
	"io"
	"testing"
)

// TestOutputAfterTheEndMarkIsReadUntilThePipeCloses: a program the turn
// started keeps the turn's output open after the end mark and writes more
// than a pipe holds. Its writes succeed, and the reader ends when it closes
// the pipe.
func TestOutputAfterTheEndMarkIsReadUntilThePipeCloses(t *testing.T) {
	o, err := newTurnOutput()
	if err != nil {
		t.Fatal(err)
	}
	var got []byte
	done := make(chan struct{})
	go func() {
		defer close(done)
		o.read(t.Context(), func(_ context.Context, r io.Reader) error {
			got, err = io.ReadAll(r)
			return err
		})
	}()
	if _, err := o.w.Write([]byte("result")); err != nil {
		t.Fatal(err)
	}
	// The turn's own process exited: the mark goes in, and the program it
	// started still holds the write end.
	if _, err := o.w.Write(o.mark); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-o.answer:
		if err != nil || string(got) != "result" {
			t.Fatalf("Succeeded read %q: %v", got, err)
		}
	case <-t.Context().Done():
		t.Fatal("no answer at the end mark")
	}
	if _, err := o.w.Write(bytes.Repeat([]byte("x"), 1<<20)); err != nil {
		t.Fatalf("a write after the end mark: %v", err)
	}
	select {
	case <-done:
		t.Fatal("the reader ended while the program still held the pipe")
	default:
	}
	_ = o.w.Close()
	select {
	case <-done:
	case <-t.Context().Done():
		t.Fatal("the reader did not end when the pipe closed")
	}
}
