//go:build !windows

package main

import (
	"context"

	"github.com/openabstractions/abstraction-facade/go/abstraction/facade/applications"
)

// retireReplacedProducts has nothing to remove: replaced packages are
// Windows Installer products.
func (*applicationsHost) retireReplacedProducts(context.Context, applications.Integration) {}
