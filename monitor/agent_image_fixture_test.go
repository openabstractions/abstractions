package main

import (
	"context"
	"errors"
)

type agentFixtureImage struct {
	closed       bool
	program, key string
}

func (f *agentFixtureImage) Program() string {
	if f.program != "" {
		return f.program
	}
	return fixtureGatewayProgram
}
func (f *agentFixtureImage) FileKey() string {
	if f.key != "" {
		return f.key
	}
	return "fixture-key"
}
func (f *agentFixtureImage) Check(context.Context) error {
	if f.closed {
		return errors.New("closed")
	}
	return nil
}
func (f *agentFixtureImage) Close() error { f.closed = true; return nil }
