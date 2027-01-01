package model

import "strings"

// Health values of a disk whose SMART data was not read.
const (
	// SmartHealthStandby: the disk is spun down and was deliberately not woken.
	SmartHealthStandby = "STANDBY"
	// SmartHealthUnknown: smartctl gave no answer (no SMART support, no
	// permission, timeout).
	SmartHealthUnknown = "UNKNOWN"
)

// SmartHealthIsStandby reports whether the disk was skipped because it sleeps.
func SmartHealthIsStandby(health string) bool {
	return strings.EqualFold(strings.TrimSpace(health), SmartHealthStandby)
}

// SmartHealthIsUnread reports whether health carries no verdict on the disk.
func SmartHealthIsUnread(health string) bool {
	return SmartHealthIsStandby(health) || strings.EqualFold(strings.TrimSpace(health), SmartHealthUnknown)
}

// SmartHealthIsFailed reports whether the disk failed its self-assessment.
func SmartHealthIsFailed(health string) bool {
	return strings.Contains(strings.ToUpper(health), "FAIL")
}

// KeepSmartFailure returns the health to use given the last known one: a disk
// that could not be read now keeps a failure seen at its last read, until a
// real read says otherwise.
func KeepSmartFailure(health, previous string) string {
	if SmartHealthIsUnread(health) && SmartHealthIsFailed(previous) {
		return previous
	}
	return health
}
