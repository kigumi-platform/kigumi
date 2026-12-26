package core

import (
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// userHZ is the unit of /proc/<pid>/stat's CPU times, as procfs assumes:
// it is 100 on every Linux build of note.
const userHZ = 100

var (
	buildInfoDesc = prometheus.NewDesc("kigumi_build_info", "1, labelled with core's version and the Go it was built with.", []string{"version", "goversion"}, nil)
	reloadsDesc   = prometheus.NewDesc("kigumi_config_reloads_total", "Reloads of kigumi.yml while core ran, by result (applied, rejected).", []string{"result"}, nil)
	startTimeDesc = prometheus.NewDesc("kigumi_start_time_seconds", "When core started, in Unix seconds.", nil, nil)
	pluginCPUDesc = prometheus.NewDesc("kigumi_plugin_cpu_seconds_total", "CPU time a managed plugin's process has used, user and system, since it last started.", []string{"plugin"}, nil)
	pluginRSSDesc = prometheus.NewDesc("kigumi_plugin_resident_memory_bytes", "Resident memory of a managed plugin's process.", []string{"plugin"}, nil)
)

// coreCollector reports core's build and start, and the CPU and memory of
// the managed plugins' processes, read from /proc at scrape time: Linux
// only, absent elsewhere. Only each plugin's own process is read, not the
// processes it starts.
type coreCollector struct {
	version string
	started time.Time
	pids    func() map[string]int // the managed plugins' live pids, by name
	reloads *[2]atomic.Int64      // of kigumi.yml, by result
	proc    string                // /proc, or a stand-in in tests
}

func (k *coreCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- buildInfoDesc
	ch <- startTimeDesc
	ch <- pluginCPUDesc
	ch <- pluginRSSDesc
	ch <- reloadsDesc
}

func (k *coreCollector) Collect(ch chan<- prometheus.Metric) {
	version := k.version
	if version == "" {
		version = "unknown"
	}
	ch <- prometheus.MustNewConstMetric(buildInfoDesc, prometheus.GaugeValue, 1, version, runtime.Version())
	ch <- prometheus.MustNewConstMetric(startTimeDesc, prometheus.GaugeValue, float64(k.started.UnixNano())/1e9)
	if k.reloads != nil {
		for i, result := range []string{resultApplied: "applied", resultRejected: "rejected"} {
			ch <- prometheus.MustNewConstMetric(reloadsDesc, prometheus.CounterValue, float64(k.reloads[i].Load()), result)
		}
	}
	for name, pid := range k.pids() {
		dir := k.proc + "/" + strconv.Itoa(pid)
		if cpu, ok := procCPU(dir); ok {
			ch <- prometheus.MustNewConstMetric(pluginCPUDesc, prometheus.CounterValue, cpu, name)
		}
		if rss, ok := procRSS(dir); ok {
			ch <- prometheus.MustNewConstMetric(pluginRSSDesc, prometheus.GaugeValue, rss, name)
		}
	}
}

// pluginPIDs is the managed plugins' live pids, by name.
func (c *Core) pluginPIDs() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	pids := make(map[string]int, len(c.procs))
	for name, p := range c.procs {
		if pid := p.PID(); pid > 0 {
			pids[name] = pid
		}
	}
	return pids
}

// procCPU is the user and system CPU seconds in dir/stat.
func procCPU(dir string) (float64, bool) {
	b, err := os.ReadFile(dir + "/stat")
	if err != nil {
		return 0, false
	}
	// The command name, field 2, is in parentheses and may hold spaces and
	// parentheses of its own: the fields go on after the last ")".
	i := strings.LastIndexByte(string(b), ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(string(b[i+1:])) // from field 3, state
	if len(f) < 13 {
		return 0, false
	}
	utime, err1 := strconv.ParseUint(f[11], 10, 64) // field 14
	stime, err2 := strconv.ParseUint(f[12], 10, 64) // field 15
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return float64(utime+stime) / userHZ, true
}

// procRSS is the resident memory in dir/statm, in bytes.
func procRSS(dir string) (float64, bool) {
	b, err := os.ReadFile(dir + "/statm")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) < 2 {
		return 0, false
	}
	pages, err := strconv.ParseUint(f[1], 10, 64)
	if err != nil {
		return 0, false
	}
	return float64(pages) * float64(os.Getpagesize()), true
}
