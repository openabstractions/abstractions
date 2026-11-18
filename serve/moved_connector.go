package main

import (
	"context"

	asks "github.com/openabstractions/abstraction-asks/go"
	wire "github.com/openabstractions/abstraction-facade/go/abstraction/facade"
	"github.com/openabstractions/abstraction-identity/fileid"
	rights "github.com/openabstractions/abstraction-rights/go/abstraction/rights/api"
	"github.com/openabstractions/abstractions/mcp-gateway/gateway/nativecli"
)

// movedConnectorCaller reports a caller program that is a connector copy Setup
// moved aside when it published an update. Windows names a running process by
// its moved image, so an agent app that kept running the previous connector
// reconnects under that throwaway path.
func movedConnectorCaller(program string) bool {
	_, moved := nativecli.MovedAgentImage(program)
	return moved
}

// movedConnectorStanding keeps a moved-aside helper's standing until it exits.
// A running process keeps the standing of the image it
// runs: the file at the caller's moved path, opened with no extra links, must
// carry the exact key one enrolled application recorded as its kept image
// (MovedKey), and read as an enrolled image is read, it must carry the signer
// that application recorded: Windows keeps a file ID when its bytes are
// written in place. The caller is then decided as that application's
// registered program. Any other moved file matches no pin and keeps the
// moved path, which every rights decision denies. No question names a moved
// path: the person question paths keep refusing moved callers themselves.
func (d *applicationDirectory) movedConnectorStanding(ctx context.Context, s rights.Subject) (rights.Subject, bool) {
	if !movedConnectorCaller(s.Program) || s.Account != d.owner {
		return s, false
	}
	file, err := fileid.Open(ctx, fileid.Self, s.Program, fileid.Options{Links: fileid.RefuseLinks})
	if err != nil {
		return s, false
	}
	key := ""
	if !file.FileID().IsDir() && file.FileID().Links() == 1 {
		key = file.FileID().Key()
	}
	file.Close()
	if key == "" || !d.lock(ctx) {
		return s, false
	}
	program, binding, matches := "", "", 0
	var signer asks.Publisher
	err = d.withRegistrationReadLocked(ctx, func(map[string]wire.ApplicationDescriptor) error {
		marks, _, err := d.readSelfMarksAtDescriptorLocked(ctx)
		if err != nil {
			return err
		}
		for _, m := range marks {
			if m.Kind == "agent" && m.Agent != nil && !m.Removing && m.Agent.State == "enrolled" && m.Agent.Account == d.owner && m.Agent.MovedKey != "" && m.Agent.MovedKey == key && m.Program != "" {
				program, binding, signer, matches = m.Program, m.Agent.Binding, m.publisher(), matches+1
			}
		}
		return nil
	})
	d.unlock()
	if err != nil || matches != 1 {
		return s, false
	}
	// The image must carry the signer it had before the move.
	image, _, err := d.admittedAgentImageVerdict(ctx, s.Program, binding)
	if err != nil || image.Key != key || image.Publisher.Subject != signer.Subject || image.Publisher.Trusted != signer.Trusted {
		return s, false
	}
	s.Program = program
	return s, true
}
