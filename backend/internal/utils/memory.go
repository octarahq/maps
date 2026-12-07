package utils

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
)

func ReadCgroupMemoryLimit() int64 {
	candidates := []string{
		"/sys/fs/cgroup/memory.max",
		"/sys/fs/cgroup/memory/memory.limit_in_bytes",
	}
	for _, path := range candidates {
		b, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		raw := strings.TrimSpace(string(b))
		if raw == "" || raw == "max" {
			continue
		}
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v <= 0 || v >= (1<<50) {
			continue
		}
		return v
	}
	return 0
}

func ConfigureRuntimeMemoryLimit(fraction float64) (cgroupLimit int64, softLimit int64) {
	cgroupLimit = ReadCgroupMemoryLimit()
	if cgroupLimit <= 0 {
		return 0, 0
	}
	softLimit = int64(float64(cgroupLimit) * fraction)
	const minSoftLimit = 512 << 20
	if softLimit < minSoftLimit {
		softLimit = minSoftLimit
	}
	debug.SetMemoryLimit(softLimit)
	return cgroupLimit, softLimit
}

func ReadProcMemMiB(field string) int64 {
	b, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return -1
	}
	prefix := field + ":"
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, prefix) {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return kb / 1024
				}
			}
		}
	}
	return -1
}

func FormatMemorySummary() string {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	rss := ReadProcMemMiB("VmRSS")
	hwm := ReadProcMemMiB("VmHWM")
	if rss >= 0 {
		return fmt.Sprintf("Heap=%d MiB | RSS=%d MiB (peak %d MiB)",
			ms.HeapAlloc/(1024*1024), rss, hwm)
	}
	return fmt.Sprintf("Heap=%d MiB | Sys=%d MiB",
		ms.HeapAlloc/(1024*1024), ms.Sys/(1024*1024))
}
