//go:build !windows && !linux && !darwin

package product

import "os"

func verifiedSigner(string) publisher { return publisher{} }

func verifiedHeldSigner(*os.File) publisher { return publisher{} }

func runningProgramSigner() publisher { return publisher{} }
