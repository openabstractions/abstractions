package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"sync"

	"github.com/openabstractions/abstraction-identity/fileid"
	"golang.org/x/sys/unix"
)

// runtimeAuthority on Linux is the signature the running runtime's own image
// carries beside it, which a declaring image must share before the runtime
// trusts its declaration. A runtime whose .p7s chains to OpenAbstractions'
// release anchor has release authority. A runtime signed by a certificate on
// the development trust list has that certificate. An unsigned runtime has
// none.
type runtimeAuthority struct {
	release   bool
	subject   string
	developer []byte
}

// trustsDeclarations reports whether a runs any declaration at all.
func (a runtimeAuthority) trustsDeclarations() bool { return a.release || len(a.developer) > 0 }

// runtimeImageName names the running runtime's image, and runtimeRunningFile
// names the file the kernel runs it from; tests replace them.
var (
	runtimeImageName   = currentImageName
	runtimeRunningFile = "/proc/self/exe"
)

// unsignedRuntimeLogged writes the unsigned runtime's line once per process.
var unsignedRuntimeLogged sync.Once

// holdRuntimeAuthority holds the running image and reads its authority from
// that held image and the signature beside it. The held file must be the one
// the kernel runs this process from. The caller owns the hold.
func holdRuntimeAuthority(ctx context.Context) (*heldApplicationManifest, runtimeAuthority, error) {
	name, err := runtimeImageName()
	if err != nil {
		return nil, runtimeAuthority{}, err
	}
	runtime, err := openHeldApplicationImage(ctx, fileid.Self, name)
	if err != nil {
		return nil, runtimeAuthority{}, err
	}
	var running unix.Stat_t
	if err := unix.Stat(runtimeRunningFile, &running); err != nil || running.Dev != runtime.stamp.Dev || running.Ino != runtime.stamp.Ino {
		_ = runtime.Close()
		return nil, runtimeAuthority{}, errors.Join(errors.New("applications: the runtime's image at "+name+" is not the file this process runs"), err)
	}
	switch {
	case !runtime.Signed:
		status := runtime.Code.Status
		unsignedRuntimeLogged.Do(func() {
			log.Printf("applications: this runtime is unsigned (%s), so it trusts no app's declaration", status)
		})
		return runtime, runtimeAuthority{}, nil
	case runtime.Code.DevKeyID != "":
		return runtime, runtimeAuthority{developer: bytes.Clone(runtime.leaf)}, nil
	}
	return runtime, runtimeAuthority{release: true, subject: runtime.Code.Subject}, nil
}

// trusts reports nil when the held declaring image has the runtime's
// authority. A release runtime trusts an image whose signature chains to the
// release anchor with the runtime's subject. A developer's runtime trusts an
// image signed by the same listed certificate, in any folder.
func (a runtimeAuthority) trusts(_ context.Context, declaring *heldApplicationManifest) error {
	if declaring == nil || declaring.file == nil {
		return errors.New("applications: no declaring image is held")
	}
	switch {
	case a.release:
		if declaring.Signed && declaring.Code.DevKeyID == "" && declaring.Code.Subject == a.subject {
			return nil
		}
		return errors.Join(errImageUntrusted, errors.New("applications: the declaring image does not carry the runtime's release signature"))
	case len(a.developer) > 0:
		if declaring.Signed && declaring.Code.DevKeyID != "" && bytes.Equal(declaring.leaf, a.developer) {
			return nil
		}
		return errors.Join(errImageUntrusted, errors.New("applications: the declaring image is not signed by the runtime's developer certificate"))
	}
	return errors.Join(errImageUntrusted, errors.New("applications: this runtime trusts no app's declaration"))
}
