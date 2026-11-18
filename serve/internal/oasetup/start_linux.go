package oasetup

import (
	"fmt"
	"os"
)

func StartGuard() error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("start refused: use the installed user's unelevated session")
	}
	return nil
}
