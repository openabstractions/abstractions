package plug

import "os"

// PersonFolders are the person's folders as an agent app computes them from
// its own process environment: the home folder, the configuration folder and
// the local data folder. A folder the platform does not have is "".
type PersonFolders struct {
	Home      string
	Config    string
	LocalData string
}

// ReadPersonFolders reads the person's folders from this process's environment, the
// way an agent app started by the same person finds its own files. A plug
// reads another app's settings under them and never keeps OA's own state
// there.
func ReadPersonFolders() PersonFolders {
	var f PersonFolders
	if home, err := os.UserHomeDir(); err == nil {
		f.Home = home
	}
	if config, err := os.UserConfigDir(); err == nil {
		f.Config = config
	}
	f.LocalData = os.Getenv("LOCALAPPDATA")
	return f
}
