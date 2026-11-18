//go:build !windows && !darwin

package main

import "os"

// readSystemClockFormat reads the locale the system sets for times: LC_ALL,
// then LC_TIME, then LANG. The page writes dates with Intl in it. "C" and
// "POSIX", with or without a charset, name no region.
func readSystemClockFormat() clockFormat {
	for _, name := range []string{"LC_ALL", "LC_TIME", "LANG"} {
		if tag := localeTag(os.Getenv(name)); tag != "" && tag != "C" && tag != "POSIX" {
			return clockFormat{Locale: tag}
		}
	}
	return clockFormat{}
}
