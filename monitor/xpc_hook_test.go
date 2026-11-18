//go:build oa_xpctest

package main

import "github.com/openabstractions/abstraction-facade/go-core/xpctest"

func init() {
	xpcMain, xpcEndpointFor, xpcSecondEndpointFor = xpctest.Main, xpctest.Endpoint, xpctest.SecondEndpoint
	xpcSignProgram = xpctest.SignProgram
}
