package main

// messageStartNativeSession is the place a start runs in on Linux: the
// account, as applicationSessionFact names every caller of it.
func messageStartNativeSession() (string, error) {
	return linuxAccountSession, nil
}
