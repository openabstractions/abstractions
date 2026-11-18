package main

import (
	"context"
	"errors"
	"os"

	identity "github.com/openabstractions/abstraction-identity"
	"github.com/openabstractions/abstraction-identity/fileid"
)

// helperSigner is the team and signing identifier of a code signature
// anchored to Apple.
type helperSigner struct {
	Team       string `json:"team"`
	Identifier string `json:"identifier"`
}

// runningHelperSigner is the signer of a helper's running code, read from
// its verified signature. ok is false for code proven below a bound
// signature, an untrusted or ad hoc signature, and a team the signer wrote
// itself.
func runningHelperSigner(code identity.Code, proven bool) (helperSigner, bool) {
	if !proven || !code.Trusted || !code.TeamAnchored || code.TeamID == "" || code.Product == "" {
		return helperSigner{}, false
	}
	return helperSigner{Team: code.TeamID, Identifier: code.Product}, true
}

// movedHelperSignerRecorded checks a moved helper's running signer against
// the signer its app's mark recorded for the image it moved from. A mark
// that recorded none leaves the decision to the placed file.
func movedHelperSignerRecorded(running helperSigner, recorded *helperSigner) bool {
	return recorded == nil || *recorded == running
}

// movedHelperBySigner admits a moved helper whose running image has no file
// key, by its signature. The process names its program file. That file is
// held and its key must be the mark's MovedKey or the key this runtime
// already admitted it with. The held file must carry the running signer.
// With a signer recorded in the mark, the running signer must equal it.
// Without one, the running signer must be anchored to Apple and the held
// file decides. In both forms the file at the app's place, checked by the
// returned check, must carry the running signer and meet the runtime's own
// team requirement. cause is "" when the helper is admitted so far; key is
// the held file's key.
func movedHelperBySigner(ctx context.Context, code identity.Code, proofErr error, program string, agent *applicationAgentMark, keptKey string) (key string, check func(*os.File) error, cause string, attrs []any) {
	running, ok := runningHelperSigner(code, proofErr == nil)
	if !ok {
		return "", nil, "the helper has no recorded image and its running code carries no signature anchored to Apple", []any{"error", proofErr}
	}
	if !movedHelperSignerRecorded(running, agent.MovedSigner) {
		return "", nil, "the helper's signature is not the one its app recorded", []any{"team", running.Team, "identifier", running.Identifier}
	}
	key, err := movedHelperFileSigned(ctx, program, running)
	if err != nil {
		return "", nil, "the helper's file is not signed by its running signer", []any{"error", err}
	}
	if key != agent.MovedKey && (keptKey == "" || key != keptKey) {
		return "", nil, "the helper runs another image than the app's previous one", []any{"image", key, "previous", agent.MovedKey}
	}
	check = func(f *os.File) error {
		if err := placedHelperHasSigner(f, running); err != nil {
			return err
		}
		return placedHelperRuntimeTeam(f)
	}
	return key, check, "", nil
}

// movedHelperFileSigned holds program, a single-named file, checks it
// carries signer and answers its file key.
func movedHelperFileSigned(ctx context.Context, program string, signer helperSigner) (key string, err error) {
	h, err := fileid.Open(ctx, fileid.Self, program, fileid.Options{Links: fileid.RefuseLinks, Read: true})
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, h.Close()) }()
	if h.FileID().IsDir() || h.FileID().Links() != 1 {
		return "", errors.New("moved helper: a single-named file required")
	}
	if err := placedHelperHasSigner(h.File(), signer); err != nil {
		return "", err
	}
	return h.FileID().Key(), nil
}
