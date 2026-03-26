package sentienteye

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SystemMetrics captures host-level resource usage for heartbeat reporting.
type SystemMetrics struct {
	CPUPercent        float64 `json:"cpuPercent"`
	NumCPU            int     `json:"numCPU"`
	MemUsedMB         int64   `json:"memUsedMB"`
	MemTotalMB        int64   `json:"memTotalMB"`
	MemPercent        float64 `json:"memPercent"`
	DiskUsedGB        float64 `json:"diskUsedGB"`
	DiskTotalGB       float64 `json:"diskTotalGB"`
	DiskPercent       float64 `json:"diskPercent"`
	GPUName           string  `json:"gpuName,omitempty"`
	GPUType           string  `json:"gpuType,omitempty"`
	NetBytesSent      int64   `json:"netBytesSent"`
	NetBytesRecv      int64   `json:"netBytesRecv"`
	Goroutines        int     `json:"goroutines"`
	Platform          string  `json:"platform"`
	ProcessCPUPercent float64 `json:"processCpuPercent"`
	ProcessMemMB      int64   `json:"processMemMB"`
	ProcessThreads    int     `json:"processThreads"`
	LoadAvg1          float64 `json:"loadAvg1"`
	LoadAvg5          float64 `json:"loadAvg5"`
	LoadAvg15         float64 `json:"loadAvg15"`
}

var (
	metricsMu       sync.Mutex
	metricsCached   SystemMetrics
	metricsCachedAt time.Time
)

const metricsCacheTTL = 60 * time.Second

// CollectSystemMetrics gathers system-level metrics for heartbeat payloads.
func CollectSystemMetrics() SystemMetrics {
	now := time.Now()
	metricsMu.Lock()
	defer metricsMu.Unlock()

	if !metricsCachedAt.IsZero() && now.Sub(metricsCachedAt) < metricsCacheTTL {
		cached := metricsCached
		cached.Goroutines = runtime.NumGoroutine()
		return cached
	}

	m := SystemMetrics{
		Goroutines: runtime.NumGoroutine(),
		NumCPU:     runtime.NumCPU(),
		Platform:   runtime.GOOS + "/" + runtime.GOARCH,
	}

	switch runtime.GOOS {
	case "darwin":
		m.CPUPercent = darwinCPU()
		m.MemUsedMB, m.MemTotalMB, m.MemPercent = darwinMem()
		m.DiskUsedGB, m.DiskTotalGB, m.DiskPercent = diskUsage("/")
		m.GPUName, m.GPUType = darwinGPU()
	case "linux":
		m.CPUPercent = linuxCPU()
		m.MemUsedMB, m.MemTotalMB, m.MemPercent = linuxMem()
		m.DiskUsedGB, m.DiskTotalGB, m.DiskPercent = diskUsage("/")
		m.GPUName, m.GPUType = linuxGPU()
	}

	m.ProcessCPUPercent, m.ProcessMemMB, m.ProcessThreads = processMetrics()
	m.LoadAvg1, m.LoadAvg5, m.LoadAvg15 = loadAverage()

	metricsCached = m
	metricsCachedAt = now
	return m
}

func (m SystemMetrics) String() string {
	gpu := ""
	if m.GPUName != "" {
		gpu = fmt.Sprintf(" GPU=%s", m.GPUName)
	}
	return fmt.Sprintf("CPU=%.1f%% MEM=%.1f%% (%dMB/%dMB) DISK=%.1f%% goroutines=%d%s",
		m.CPUPercent, m.MemPercent, m.MemUsedMB, m.MemTotalMB, m.DiskPercent, m.Goroutines, gpu)
}

func darwinCPU() float64 {
	out, err := exec.Command("sh", "-c", `top -l 1 -n 0 | grep "CPU usage" | awk '{print $3}' | tr -d '%'`).Output()
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return v
}

func darwinMem() (int64, int64, float64) {
	out, err := exec.Command("sysctl", "-n", "hw.memsize").Output()
	if err != nil {
		return 0, 0, 0
	}
	totalBytes, _ := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	totalMB := totalBytes / 1048576

	out2, err := exec.Command("sh", "-c", `vm_stat | awk '/Pages active/ {print $3}' | tr -d '.'`).Output()
	if err != nil {
		return 0, totalMB, 0
	}
	activePages, _ := strconv.ParseInt(strings.TrimSpace(string(out2)), 10, 64)
	usedMB := activePages * 16384 / 1048576

	pct := 0.0
	if totalMB > 0 {
		pct = float64(usedMB) / float64(totalMB) * 100
	}
	return usedMB, totalMB, pct
}

func darwinGPU() (string, string) {
	out, err := exec.Command("system_profiler", "SPDisplaysDataType").Output()
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Chipset Model:") || strings.HasPrefix(line, "Chip:") {
			name := strings.TrimPrefix(line, "Chipset Model:")
			name = strings.TrimPrefix(name, "Chip:")
			return strings.TrimSpace(name), "apple"
		}
	}
	return "", ""
}

func linuxCPU() float64 {
	out, err := exec.Command("sh", "-c", `grep 'cpu ' /proc/stat | awk '{usage=($2+$4)*100/($2+$4+$5)} END {printf "%.1f", usage}'`).Output()
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	return v
}

func linuxMem() (int64, int64, float64) {
	out, err := exec.Command("sh", "-c", `free -m | awk 'NR==2 {print $2, $3}'`).Output()
	if err != nil {
		return 0, 0, 0
	}
	parts := strings.Fields(strings.TrimSpace(string(out)))
	if len(parts) < 2 {
		return 0, 0, 0
	}
	total, _ := strconv.ParseInt(parts[0], 10, 64)
	used, _ := strconv.ParseInt(parts[1], 10, 64)
	pct := 0.0
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return used, total, pct
}

func linuxGPU() (string, string) {
	out, err := exec.Command("nvidia-smi", "--query-gpu=name", "--format=csv,noheader,nounits").Output()
	if err == nil && len(out) > 0 {
		return strings.TrimSpace(string(out)), "nvidia"
	}
	return "", ""
}

func diskUsage(path string) (float64, float64, float64) {
	out, err := exec.Command("df", "-k", path).Output()
	if err != nil {
		return 0, 0, 0
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) < 2 {
		return 0, 0, 0
	}
	fields := strings.Fields(lines[1])
	if len(fields) < 4 {
		return 0, 0, 0
	}
	totalKB, _ := strconv.ParseFloat(fields[1], 64)
	usedKB, _ := strconv.ParseFloat(fields[2], 64)
	totalGB := totalKB / 1048576
	usedGB := usedKB / 1048576
	pct := 0.0
	if totalGB > 0 {
		pct = usedGB / totalGB * 100
	}
	return usedGB, totalGB, pct
}

func processMetrics() (cpuPct float64, memMB int64, threads int) {
	pid := os.Getpid()
	pidStr := strconv.Itoa(pid)

	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("ps", "-o", "%cpu=", "-p", pidStr).Output()
		if err == nil {
			cpuPct, _ = strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
		}
		out2, err := exec.Command("ps", "-o", "rss=", "-p", pidStr).Output()
		if err == nil {
			rssKB, _ := strconv.ParseInt(strings.TrimSpace(string(out2)), 10, 64)
			memMB = rssKB / 1024
		}
	case "linux":
		data, err := os.ReadFile("/proc/self/status")
		if err == nil {
			scanner := bufio.NewScanner(strings.NewReader(string(data)))
			for scanner.Scan() {
				line := scanner.Text()
				if strings.HasPrefix(line, "VmRSS:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						rssKB, _ := strconv.ParseInt(fields[1], 10, 64)
						memMB = rssKB / 1024
					}
				}
				if strings.HasPrefix(line, "Threads:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						threads, _ = strconv.Atoi(fields[1])
					}
				}
			}
		}
	}

	if memMB == 0 {
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		memMB = int64(ms.Sys) / (1024 * 1024)
	}

	return
}

func loadAverage() (load1, load5, load15 float64) {
	switch runtime.GOOS {
	case "darwin":
		out, err := exec.Command("sysctl", "-n", "vm.loadavg").Output()
		if err == nil {
			s := strings.TrimSpace(string(out))
			s = strings.Trim(s, "{ }")
			fields := strings.Fields(s)
			if len(fields) >= 3 {
				load1, _ = strconv.ParseFloat(fields[0], 64)
				load5, _ = strconv.ParseFloat(fields[1], 64)
				load15, _ = strconv.ParseFloat(fields[2], 64)
			}
		}
	case "linux":
		data, err := os.ReadFile("/proc/loadavg")
		if err == nil {
			fields := strings.Fields(string(data))
			if len(fields) >= 3 {
				load1, _ = strconv.ParseFloat(fields[0], 64)
				load5, _ = strconv.ParseFloat(fields[1], 64)
				load15, _ = strconv.ParseFloat(fields[2], 64)
			}
		}
	}
	return
}
