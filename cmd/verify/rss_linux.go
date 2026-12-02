//go:build linux

package main

import "syscall"

func getRSSBytes() (peakRSS, curRSS, privateBytes uint64) {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err == nil && ru.Maxrss > 0 {
		peak := uint64(ru.Maxrss) * 1024
		return peak, peak, 0
	}
	return 0, 0, 0
}
