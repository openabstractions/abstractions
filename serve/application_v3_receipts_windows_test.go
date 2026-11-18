//go:build windows

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A junction in place of the receipt results folder carries every result
// read and write outside the private state. Go reports a junction as an
// irregular file, never a symbolic link, so the store refuses both.
func TestApplicationV3ReceiptResultsJunctionFailsClosed(t *testing.T) {
	for _, fixtures := range []struct {
		name      string
		completed bool
	}{{name: "empty"}, {name: "completed-result", completed: true}} {
		t.Run(fixtures.name, func(t *testing.T) {
			s := receiptStore(t, t.TempDir())
			if fixtures.completed {
				_, tok := receiptAdmit(t, s, receiptRequest(10))
				if err := s.finish(context.Background(), *tok, []byte("protected")); err != nil {
					t.Fatal(err)
				}
			}
			results := filepath.Join(s.dir, "results")
			outside := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Rename(results, outside); err != nil {
				t.Fatal(err)
			}
			junction(t, results, outside)
			before := receiptNames(t, outside)
			_, token, err := s.admit(context.Background(), receiptRequest(11))
			if token != nil || !errors.Is(err, errApplicationV3ReceiptCorrupt) {
				t.Fatalf("admit through a junctioned results folder: %v %v", token, err)
			}
			if after := receiptNames(t, outside); !slices.Equal(before, after) {
				t.Fatalf("the store wrote outside its state: %v became %v", before, after)
			}
		})
	}
}

func receiptNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, e := os.ReadDir(dir)
	if e != nil {
		t.Fatal(e)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}
