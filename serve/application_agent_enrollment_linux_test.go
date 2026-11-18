package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

const linuxAgentCallerSocket = "OA_TEST_LINUX_AGENT_CALLER_SOCKET"

// linuxAgentImage copies this test program, an ELF executable, into a private
// folder the way Setup copies the installed gateway into agent-integrations.
func linuxAgentImage(t *testing.T, name string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	path := filepath.Join(root, name)
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0700)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestLinuxAgentCallerHelper is the child half of
// TestLinuxAgentImageKeyIsTheBoundCallerKey: it connects and waits.
func TestLinuxAgentCallerHelper(t *testing.T) {
	socket := os.Getenv(linuxAgentCallerSocket)
	if socket == "" {
		t.Skip("child half of TestLinuxAgentImageKeyIsTheBoundCallerKey")
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	io.Copy(io.Discard, os.Stdin)
}

// The image Setup enrolls and the program the runtime binds on a Linux
// AF_UNIX connection name the same file: the enrollment's key is the key the
// runtime reads for a caller running that image.
func TestLinuxAgentImageKeyIsTheBoundCallerKey(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	program := linuxAgentImage(t, "oa-opencode-integration")
	image, err := readApplicationAgentImage(ctx, program, "fixture-binding")
	if err != nil {
		t.Fatal(err)
	}
	if image.Key == "" || image.Binding != "fixture-binding" || image.Publisher != (asks.Publisher{}) {
		t.Fatal("invented publisher or missing identity", image)
	}

	socket := filepath.Join(t.TempDir(), "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	child := exec.CommandContext(ctx, program, "-test.run=^TestLinuxAgentCallerHelper$")
	child.Env = append(os.Environ(), linuxAgentCallerSocket+"="+socket)
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	child.Stdout, child.Stderr = &output, &output
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		if err := child.Wait(); err != nil {
			t.Errorf("caller helper: %v\n%s", err, output.String())
		}
	}()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	binding, err := identity.BindConn(conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer binding.Close()
	peer, err := binding.Peer()
	if err != nil {
		t.Fatal(err)
	}
	path, err := peer.Path.AtLeast(identity.ProofBound)
	if err != nil {
		t.Fatal(err)
	}
	held, err := fileid.Open(ctx, fileid.Self, path, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		t.Fatal(err)
	}
	key := held.FileID().Key()
	held.Close()
	if identity.NormalizeSubjectProgram(path) != image.Program || key != image.Key {
		t.Fatalf("bound caller %s (%s), enrolled image %s (%s)", path, key, image.Program, image.Key)
	}
}

func TestLinuxAgentImageRefusesNonExecutablesAndLinks(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"script", "not-executable", "foreign-machine", "python"} {
		t.Run(name, func(t *testing.T) {
			p := linuxAgentImage(t, name)
			switch name {
			case "script":
				if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
					t.Fatal(err)
				}
			case "not-executable":
				if err := os.Chmod(p, 0600); err != nil {
					t.Fatal(err)
				}
			case "foreign-machine":
				raw, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				raw[18], raw[19] = 0x28, 0 // EM_ARM, a 32-bit machine
				if err := os.WriteFile(p, raw, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := readApplicationAgentImage(ctx, p, "binding"); err == nil {
				t.Fatal("non-agent image accepted")
			}
		})
	}
	for _, kind := range []string{"hardlink", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			p := linuxAgentImage(t, "agent")
			alias := p + ".alias"
			link := os.Link
			if kind == "symlink" {
				link = os.Symlink
			}
			if err := link(p, alias); err != nil {
				t.Fatal(err)
			}
			if _, err := readApplicationAgentImage(ctx, alias, "binding"); err == nil {
				t.Fatal("linked image accepted")
			}
		})
	}
}
