//go:build windows

package tui

import (
	"syscall"
	"unsafe"
)

var (
	kernel32DLL              = syscall.NewLazyDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32DLL.NewProc("GlobalMemoryStatusEx")
	procGetSystemPowerStatus = kernel32DLL.NewProc("GetSystemPowerStatus")
)

type memoryStatusEx struct {
	dwLength                uint32
	dwMemoryLoad            uint32
	ullTotalPhys            uint64
	ullAvailPhys            uint64
	ullTotalPageFile        uint64
	ullAvailPageFile        uint64
	ullTotalVirtual         uint64
	ullAvailVirtual         uint64
	ullAvailExtendedVirtual uint64
}

type systemPowerStatus struct {
	ACLineStatus        byte
	BatteryFlag         byte
	BatteryLifePercent  byte
	SystemStatusFlag    byte
	BatteryLifeTime     uint32
	BatteryFullLifeTime uint32
}

func readRAMInfo() (used, total uint64, pct float64, ok bool) {
	var mem memoryStatusEx
	mem.dwLength = uint32(unsafe.Sizeof(mem))
	r, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&mem)))
	if r == 0 || mem.ullTotalPhys == 0 {
		return 0, 0, 0, false
	}
	total = mem.ullTotalPhys
	if mem.ullAvailPhys <= total {
		used = total - mem.ullAvailPhys
	}
	pct = float64(used) / float64(total) * 100
	return used, total, pct, true
}

func readBatteryInfo() (pct int, charging bool, ok bool) {
	var ps systemPowerStatus
	r, _, _ := procGetSystemPowerStatus.Call(uintptr(unsafe.Pointer(&ps)))
	if r == 0 {
		return 0, false, false
	}
	// 128 = no system battery, 255 = unknown status/percent.
	if ps.BatteryFlag == 128 || ps.BatteryFlag == 255 || ps.BatteryLifePercent == 255 || ps.BatteryLifePercent > 100 {
		return 0, false, false
	}
	charging = ps.ACLineStatus == 1 || (ps.BatteryFlag&8) != 0
	return int(ps.BatteryLifePercent), charging, true
}
