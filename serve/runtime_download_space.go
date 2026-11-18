package main

import "github.com/openabstractions/abstractions/serve/internal/downloadspace"

// localDownloadDiskSpace reads the free and total bytes of a folder's
// volume; tests replace it.
var localDownloadDiskSpace = downloadspace.Read

// The local download floor is independent of the NAS archive's reserve.
func checkLocalDownloadSpace(folder string, additional int64) error {
	return checkDownloadReserve(folder, additional, localDownloadDiskSpace)
}

// localSpaceAboveFloor is the bytes a folder's volume has above the download
// floor, for the adaptive job pool [DL-R58]. A volume whose space cannot be
// read answers false.
func localSpaceAboveFloor(folder string) (int64, bool) {
	free, total, err := localDownloadDiskSpace(folder)
	if err != nil {
		return 0, false
	}
	floor := downloadspace.Floor(total)
	if free < floor {
		return 0, true
	}
	return int64(min(free-floor, 1<<62)), true
}

func checkDownloadReserve(folder string, additional int64, read func(string) (free, total uint64, err error)) error {
	return (downloadspace.Policy{Read: read, Format: humanBytes, Warn: runtimeWarning}).Check(folder, additional)
}
