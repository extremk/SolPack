//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

type processMemoryCountersEx struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
	PrivateUsage               uintptr
}

var (
	modPsapi   = syscall.NewLazyDLL("psapi.dll")
	modKernel  = syscall.NewLazyDLL("kernel32.dll")
	procGetMem = modPsapi.NewProc("GetProcessMemoryInfo")
	procGetCur = modKernel.NewProc("GetCurrentProcess")
)

func getRSSBytes() (peakRSS, curRSS, privateBytes uint64) {
	h, _, _ := procGetCur.Call()
	var pmc processMemoryCountersEx
	pmc.CB = uint32(unsafe.Sizeof(pmc))
	r, _, _ := procGetMem.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.CB))
	if r != 0 {
		return uint64(pmc.PeakWorkingSetSize), uint64(pmc.WorkingSetSize), uint64(pmc.PrivateUsage)
	}
	return 0, 0, 0
}
