package bridge

import "syscall"

// ClockSynced: the kernel clock is kept by NTP (timesyncd, chrony, ntpd): adjtimex has no STA_UNSYNC
// and does not report TIME_ERROR. Before the first sync, or without a time daemon, it is false.
func ClockSynced() bool {
	const staUnsync, timeError = 0x0040, 5
	var t syscall.Timex
	state, err := syscall.Adjtimex(&t)
	return err == nil && state != timeError && t.Status&staUnsync == 0
}
