//go:build oa_xpctest

package main

import "github.com/openabstractions/abstraction-facade/go-core/xpctest"

func init() {
	xpcMain, xpcEndpointFor, xpcNamespaces = xpctest.Main, xpctest.Endpoint, xpctest.Namespaces
	xpcSignProgram = xpctest.SignProgram
}
