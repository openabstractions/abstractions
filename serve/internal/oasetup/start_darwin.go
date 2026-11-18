package oasetup

import (
	"errors"

	"os"
)

func StartGuard() error {
	if os.Geteuid() == 0 {
		return errors.New("start refused: use the installed user's graphical session")
	}
	return nil
}
