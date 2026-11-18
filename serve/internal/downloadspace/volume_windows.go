package downloadspace

import "golang.org/x/sys/windows"

// Read returns the free and total bytes of the volume holding folder.
func Read(folder string) (free, total uint64, err error) {
	path, err := windows.UTF16PtrFromString(folder)
	if err != nil {
		return 0, 0, err
	}
	err = windows.GetDiskFreeSpaceEx(path, &free, &total, nil)
	return
}
