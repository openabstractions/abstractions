//go:build unix

package downloadspace

import "golang.org/x/sys/unix"

// Read returns the bytes an unprivileged writer may still use and the total
// bytes of the volume holding folder.
func Read(folder string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(folder, &st); err != nil {
		return 0, 0, err
	}
	size := uint64(st.Bsize)
	return uint64(st.Bavail) * size, uint64(st.Blocks) * size, nil
}
