package main

import (
	"os/exec"
	"strings"
)

// readSystemClockFormat reads the Mac's region and its forced 12- or
// 24-hour clock; the page writes dates with Intl in that region.
func readSystemClockFormat() clockFormat {
	read := func(key string) string {
		out, err := exec.Command("/usr/bin/defaults", "read", "-g", key).Output()
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	f := clockFormat{Locale: localeTag(strings.SplitN(read("AppleLocale"), "@", 2)[0])}
	if read("AppleICUForce24HourTime") == "1" {
		f.Hour12 = "0"
	} else if read("AppleICUForce12HourTime") == "1" {
		f.Hour12 = "1"
	}
	return f
}
