//go:build !linux

package bridge

// ClockSynced is unknown outside Linux: say no, as donoff2 does without NTP.
func ClockSynced() bool { return false }
