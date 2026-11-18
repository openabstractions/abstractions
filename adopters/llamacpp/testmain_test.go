package llamacpp

import (
	"os"
	"testing"

	"github.com/openabstractions/abstraction-identity/testisolation/personfolders"
)

// The tests use a stand-in person's folders.
func TestMain(m *testing.M) { os.Exit(personfolders.Main(m)) }
