package main

import "path/filepath"

// diskOf names the disk that holds dir by its drive.
func diskOf(dir string) string {
	if volume := filepath.VolumeName(dir); volume != "" {
		return "disk " + volume
	}
	return "the disk that holds " + dir
}
