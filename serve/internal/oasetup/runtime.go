package oasetup

import (
	"github.com/openabstractions/abstraction-provider-kit/go/modelplace"
)

func RuntimeStateDir(platform string, getenv func(string) string, home func() (string, error)) (string, error) {
	return modelplace.RuntimeStateFor(platform, getenv, home)
}
