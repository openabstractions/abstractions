//go:build !windows

package main

import "context"

// accountPackageDeclaration has no package proof outside Windows yet: an
// agent host declaration names a file under the Windows local application
// data.
var accountPackageDeclaration = func(context.Context, string) (_ integrationDeclaration, ok, unreadable bool) {
	return integrationDeclaration{}, false, false
}
