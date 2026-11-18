package main

import (
	"strings"

	"github.com/openabstractions/abstraction-facade/go/manifest"
)

// declaredHostCarriesSigner reports whether a held host file carries the
// declared signer. key is the file's Windows signer key and subject its
// publisher subject, each "" when the platform read none. A Windows key
// matches the key and every other form matches the subject.
func declaredHostCarriesSigner(signer, key, subject string) bool {
	if strings.HasPrefix(signer, "authenticode-dn-sha256:") {
		return key != "" && key == signer
	}
	return subject != "" && subject == signer
}

// validDeclaredSigner reports a signer in one of the forms a manifest may
// declare and this runtime knows: a Windows key or a publisher subject.
func validDeclaredSigner(signer string) bool {
	form, err := manifest.DeclaredSignerForm(signer)
	if err != nil {
		return false
	}
	switch form {
	case manifest.SignerWindowsKey, manifest.SignerCertificateSubject, manifest.SignerMacSubject, manifest.SignerDevSubject:
		return true
	}
	return false
}
