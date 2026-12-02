//go:build !windows

package tui

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func readRAMInfo() (used, total uint64, pct float64, ok bool) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, 0, false
	}
	var memTotalKB, memAvailKB uint64
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			memTotalKB = v
		case "MemAvailable:":
			memAvailKB = v
		}
	}
	if memTotalKB == 0 {
		return 0, 0, 0, false
	}
	total = memTotalKB * 1024
	avail := memAvailKB * 1024
	if avail <= total {
		used = total - avail
	}
	pct = float64(used) / float64(total) * 100
	return used, total, pct, true
}

func readBatteryInfo() (pct int, charging bool, ok bool) {
	matches, err := filepath.Glob("/sys/class/power_supply/BAT*")
	if err != nil || len(matches) == 0 {
		return 0, false, false
	}
	for _, dir := range matches {
		capRaw, err := os.ReadFile(filepath.Join(dir, "capacity"))
		if err != nil {
			continue
		}
		v, err := strconv.Atoi(strings.TrimSpace(string(capRaw)))
		if err != nil || v < 0 || v > 100 {
			continue
		}
		statusRaw, _ := os.ReadFile(filepath.Join(dir, "status"))
		st := strings.TrimSpace(string(statusRaw))
		return v, st == "Charging" || st == "Full", true
	}
	return 0, false, false
}
