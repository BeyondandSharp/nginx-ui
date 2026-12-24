package main

import "os"

// openLogFile opens a log file read-only for the log endpoints. Every log read
// (the paged views and the live follower) must go through this helper: on
// Windows a plain os.Open does not share delete access, so an open log handle
// blocks nginx's log rotation (rename or delete) until it is closed. The
// platform files wrap the OS call; callers close the returned handle as soon as
// they no longer need it.
func openLogFile(path string) (*os.File, error) {
	return openLogFileOS(path)
}
