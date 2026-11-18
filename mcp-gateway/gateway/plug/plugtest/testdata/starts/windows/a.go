package plug

import "golang.org/x/sys/windows"

func start() error { return windows.CreateProcess(nil, nil, nil, nil, false, 0, nil, nil, nil, nil) }
