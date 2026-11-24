package core

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// TestCoreCollector: core's build and start, and a managed plugin's CPU
// and memory as /proc tells them; a plugin /proc does not know is left out.
func TestCoreCollector(t *testing.T) {
	proc := t.TempDir()
	dir := filepath.Join(proc, "4242")
	os.MkdirAll(dir, 0o755)
	// utime 250 and stime 50 ticks; a command name with a space and a ")".
	os.WriteFile(filepath.Join(dir, "stat"), []byte("4242 (my plu) gin) S 1 4242 4242 0 -1 4194560 100 0 0 0 250 50 0 0 20 0 8 0 100 1000 25 0\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "statm"), []byte("1000 25 10 1 0 100 0\n"), 0o644)
	pids := func() map[string]int { return map[string]int{"cat": 4242, "gone": 4343} }
	k := &coreCollector{version: "1.2.3", started: time.Unix(1700000000, 500_000_000), pids: pids, proc: proc}
	reg := prometheus.NewPedanticRegistry()
	reg.MustRegister(k)
	want := `
# HELP kigumi_plugin_cpu_seconds_total CPU time a managed plugin's process has used, user and system, since it last started.
# TYPE kigumi_plugin_cpu_seconds_total counter
kigumi_plugin_cpu_seconds_total{plugin="cat"} 3
# HELP kigumi_plugin_resident_memory_bytes Resident memory of a managed plugin's process.
# TYPE kigumi_plugin_resident_memory_bytes gauge
kigumi_plugin_resident_memory_bytes{plugin="cat"} ` + strconv.Itoa(25*os.Getpagesize()) + `
# HELP kigumi_start_time_seconds When core started, in Unix seconds.
# TYPE kigumi_start_time_seconds gauge
kigumi_start_time_seconds 1.7000000005e+09
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "kigumi_plugin_cpu_seconds_total", "kigumi_plugin_resident_memory_bytes", "kigumi_start_time_seconds"); err != nil {
		t.Error(err)
	}
	mfs, _ := reg.Gather()
	var info string
	for _, mf := range mfs {
		if mf.GetName() == "kigumi_build_info" {
			for _, l := range mf.Metric[0].Label {
				info += l.GetName() + "=" + l.GetValue() + " "
			}
		}
	}
	if !strings.Contains(info, "version=1.2.3") || !strings.Contains(info, "goversion=go") {
		t.Errorf("build info %q", info)
	}
}

// TestProcSelf reads this test's own process, where /proc is.
func TestProcSelf(t *testing.T) {
	dir := "/proc/" + strconv.Itoa(os.Getpid())
	if _, err := os.Stat(dir); err != nil {
		t.Skip("no /proc")
	}
	if _, ok := procCPU(dir); !ok {
		t.Error("cannot read its CPU")
	}
	if rss, ok := procRSS(dir); !ok || rss <= 0 {
		t.Errorf("rss %v %v", rss, ok)
	}
}
