package setup

import (
	"os"

	asks "github.com/openabstractions/abstraction-asks/go"
	identity "github.com/openabstractions/abstraction-identity"
)

// agentImageSigner reads the trusted Authenticode publisher of the file held
// open; ok is false for a file without a trusted signature. Tests stand in
// for it.
var agentImageSigner = func(held *os.File) (subject string, ok bool) {
	code, _, err := identity.VerifyHeldFile(held, nil)
	if err != nil {
		return "", false
	}
	publisher := asks.CodePublisher(code)
	return publisher.Subject, publisher.Trusted && publisher.Subject != ""
}

// installedCopySigner reads the trusted publisher of the file at path;
// ok is false for a file without one or one not read now. Tests replace it.
var installedCopySigner = func(path string) (subject string, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()
	return agentImageSigner(f)
}

// runningSigner reads the trusted publisher of this program; ok is false for
// an unsigned build. Tests replace it.
var runningSigner = func() (subject string, ok bool) {
	program, err := os.Executable()
	if err != nil {
		return "", false
	}
	return installedCopySigner(program)
}

// heldCopySigner reads the trusted publisher through the held file.
var heldCopySigner = func(held *os.File) (string, bool) {
	if _, err := held.Seek(0, 0); err != nil {
		return "", false
	}
	return agentImageSigner(held)
}
