package main

import (
	"errors"
	"strconv"
)

func messageStartNativeSession() (string, error) {
	session, set, read := linuxAuditSession("/proc/self/sessionid")
	if !set || !read {
		return "", errors.New("message start: native session unavailable")
	}
	return "linux:" + strconv.FormatUint(session, 10), nil
}
