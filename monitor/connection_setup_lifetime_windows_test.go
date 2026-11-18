//go:build windows

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openabstractions/abstraction-identity/fileid"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

type connectionLockedImage struct {
	file         *os.File
	program, key string
}

func (i *connectionLockedImage) Program() string             { return i.program }
func (i *connectionLockedImage) FileKey() string             { return i.key }
func (i *connectionLockedImage) Check(context.Context) error { _, err := i.file.Stat(); return err }
func (i *connectionLockedImage) Close() error                { return i.file.Close() }

// Exercise the same non-delete-shared native hold used in real setup. A second
// window's replacement must succeed once setup joins, even if its command failed.
func TestConnectionSetupReleasesImageForAnotherWindow(t *testing.T) {
	for _, party := range []string{"claude"} {
		for _, mode := range []string{"saved", "command-failed", "pending", "pending-moved"} {
			t.Run(party+"/"+mode, func(t *testing.T) {
				root := t.TempDir()
				program, backup := filepath.Join(root, "helper.exe"), filepath.Join(root, "previous.exe")
				if err := os.WriteFile(program, []byte("inert helper"), 0600); err != nil {
					t.Fatal(err)
				}
				hold := func(context.Context) (claudePanelImage, error) {
					file, err := nativecli.OpenSource(context.Background(), program)
					if err != nil {
						return nil, err
					}
					key, err := fileid.FileKeyOf(file)
					if err != nil {
						file.Close()
						return nil, err
					}
					return &connectionLockedImage{file: file, program: program, key: key}, nil
				}
				enrolls := 0
				enroll := func(context.Context, claudePanelImage) (string, error) {
					if strings.HasPrefix(mode, "pending") && enrolls == 0 {
						enrolls++
						return "pending", nil
					}
					return "enrolled", nil
				}
				commands := 0
				command := func(context.Context, string, ...string) ([]byte, error) {
					commands++
					if err := os.Rename(program, backup); err == nil {
						t.Fatal("helper was not held during the configuration command")
					}
					if mode == "command-failed" {
						return nil, errors.New("inert vendor failure")
					}
					return json.Marshal(map[string]any{"supported": false, "outcome": "page", "scope": "user", "registration": "saved", "name": "", "program": program, "owned": true, "revision": "", "available": false})
				}
				var err error
				var connect func() error
				if party == "claude" {
					c := &claudePanelConnections{prepare: hold, enroll: enroll, admit: func(ctx context.Context, _ claudePanelImage) (claudePanelImage, error) { return hold(ctx) }, cli: func(context.Context) (claudePanelCLI, error) { return &claudePanelFixtureCLI{}, nil }, state: func() (string, error) { return root, nil }, command: command}
					throughGateway(t, c)
					defer c.close()
					connect = func() error { _, err := c.saveProject(context.Background(), fileid.FileID{}); return err }
				}
				err = connect()
				if (err != nil) != (mode == "command-failed") {
					t.Fatalf("unexpected setup result: %v", err)
				}
				// A package must be able to update the helper while the
				// person's question stands open, for hours if need be. The
				// next Connect then records and starts nothing for whatever
				// is at the path, and the person can connect again.
				if strings.HasPrefix(mode, "pending") {
					if err := os.WriteFile(program, []byte("rewritten in place"), 0600); err == nil {
						t.Fatal("the helper was rewritten in place while the question stood open")
					}
					if err := os.Rename(program, backup); err != nil {
						t.Fatal("an open question blocks the package's move", err)
					}
					if mode == "pending" {
						if err := os.WriteFile(program, []byte("another helper"), 0600); err != nil {
							t.Fatal(err)
						}
					}
					if err := connect(); !errors.Is(err, errAgentChangedDuringReview) || commands != 0 {
						t.Fatalf("Connect after the move = %v after %d commands, want the change during review and none", err, commands)
					}
					if mode == "pending-moved" {
						if err := os.Rename(backup, program); err != nil {
							t.Fatal(err)
						}
					}
					if err := connect(); err != nil {
						t.Fatalf("connecting again after the change: %v", err)
					}
				}
				if err := os.Rename(program, backup); err != nil {
					t.Fatal("completed setup still blocks another window's update", err)
				}
			})
		}
	}
}
