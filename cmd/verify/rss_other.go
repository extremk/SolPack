//go:build !windows && !linux

package main

func getRSSBytes() (peakRSS, curRSS, privateBytes uint64) {
	return 0, 0, 0
}
