package oasetup

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

func TestMain(m *testing.M) {
	os.Exit(personfolders.Main(m))
}
