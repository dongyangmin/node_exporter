// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0.

package collector

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadSystemdServiceStats(t *testing.T) {
	dir := t.TempDir()
	procDir := t.TempDir()
	oldProcPath := *procPath
	*procPath = procDir
	t.Cleanup(func() { *procPath = oldProcPath })
	files := map[string]string{
		"cpu.stat":            "usage_usec 2500000\nuser_usec 1500000\nsystem_usec 1000000\n",
		"cpu.pressure":        "some avg10=1.25 avg60=2.50 avg300=3.75 total=4000000\nfull avg10=0.10 avg60=0.20 avg300=0.30 total=500000\n",
		"cgroup.threads":      "101\n102\n103\n",
		"cgroup.procs":        "101\n102\n103\n",
		"memory.current":      "4096\n",
		"memory.swap.current": "8192\n",
		"memory.stat":         "anon 1024\nfile 2048\nactive_file 512\ninactive_file 1536\npgscan 10\npgscan_direct 2\npgsteal 8\npgsteal_direct 1\npgscan_kswapd 8\npgsteal_kswapd 7\npgfault 100\npgmajfault 3\n",
		"memory.events":       "low 1\nhigh 2\nmax 3\noom 4\noom_kill 5\noom_group_kill 6\n",
		"memory.pressure":     "some avg10=0.00 avg60=0.00 avg300=0.03 total=12182953\nfull avg10=0.00 avg60=0.00 avg300=0.03 total=12159484\n",
		"io.stat":             "8:0 rbytes=100 wbytes=200 rios=3 wios=4\n8:16 rbytes=10 wbytes=20 rios=1 wios=2\n",
	}
	for pid, contents := range map[string]struct{ sched, io string }{
		"101": {"worker (101, #threads: 1)\nnr_switches : 10\nnr_voluntary_switches : 7\nnr_involuntary_switches : 3\n", "rchar: 100\nwchar: 200\nsyscr: 3\nsyscw: 4\nread_bytes: 500\nwrite_bytes: 600\ncancelled_write_bytes: 7\n"},
		"102": {"worker (102, #threads: 1)\nnr_switches : 20\nnr_voluntary_switches : 12\nnr_involuntary_switches : 8\n", "rchar: 10\nwchar: 20\nsyscr: 1\nsyscw: 2\nread_bytes: 50\nwrite_bytes: 60\ncancelled_write_bytes: 1\n"},
	} {
		if err := os.Mkdir(filepath.Join(procDir, pid), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procDir, pid, "sched"), []byte(contents.sched), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(procDir, pid, "io"), []byte(contents.io), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := readSystemdServiceStats(dir)
	if err != nil {
		t.Fatal(err)
	}
	if stats.cpu != 2.5 || stats.cpuUser != 1.5 || stats.cpuSystem != 1 {
		t.Fatalf("unexpected CPU stats: %+v", stats)
	}
	if stats.memory != 4096 || stats.readBytes != 110 || stats.writeBytes != 220 || stats.readOps != 4 || stats.writeOps != 6 {
		t.Fatalf("unexpected memory or IO stats: %+v", stats)
	}
	if !stats.swapCurrentAvailable || stats.swapCurrent != 8192 {
		t.Fatalf("unexpected swap stats: %+v", stats)
	}
	for name, want := range map[string]float64{
		"rchar": 110, "wchar": 220, "syscr": 4, "syscw": 6,
		"read_bytes": 550, "write_bytes": 660, "cancelled_write_bytes": 8,
	} {
		if got := stats.processIO[name]; got != want {
			t.Errorf("unexpected process IO stat %s: got %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]float64{
		"low": 1, "high": 2, "max": 3, "oom": 4, "oom_kill": 5, "oom_group_kill": 6,
	} {
		if got := stats.memoryEvents[name]; got != want {
			t.Errorf("unexpected memory event %s: got %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]float64{
		"anon": 1024, "file": 2048, "active_file": 512, "inactive_file": 1536,
		"pgscan": 10, "pgscan_direct": 2, "pgsteal": 8, "pgsteal_direct": 1,
		"pgscan_kswapd": 8, "pgsteal_kswapd": 7, "pgfault": 100, "pgmajfault": 3,
	} {
		if got := stats.memoryStats[name]; got != want {
			t.Errorf("unexpected memory stat %s: got %v, want %v", name, got, want)
		}
	}
	if stats.cpuSwitches != 30 || stats.cpuVoluntarySwitches != 19 || stats.cpuInvoluntarySwitches != 11 {
		t.Fatalf("unexpected context switch stats: %+v", stats)
	}
	if stats.cpuPSI["some"].avg10 != 1.25 || stats.cpuPSI["some"].avg60 != 2.5 || stats.cpuPSI["some"].avg300 != 3.75 || stats.cpuPSI["some"].totalSeconds != 4 {
		t.Fatalf("unexpected some PSI stats: %+v", stats.cpuPSI)
	}
	if stats.cpuPSI["full"].totalSeconds != 0.5 {
		t.Fatalf("unexpected full PSI stats: %+v", stats.cpuPSI)
	}
	if stats.memoryPSI["some"].avg300 != 0.03 || stats.memoryPSI["some"].totalSeconds != 12.182953 {
		t.Fatalf("unexpected some memory PSI stats: %+v", stats.memoryPSI)
	}
	if stats.memoryPSI["full"].avg300 != 0.03 || stats.memoryPSI["full"].totalSeconds != 12.159484 {
		t.Fatalf("unexpected full memory PSI stats: %+v", stats.memoryPSI)
	}
}

func TestReadSystemdServiceStatsWithoutOptionalCPUFiles(t *testing.T) {
	dir := t.TempDir()
	for name, contents := range map[string]string{
		"cpu.stat":       "usage_usec 1\nuser_usec 1\nsystem_usec 0\n",
		"memory.current": "1\n",
		"memory.stat":    "anon 1\n",
		"io.stat":        "",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := readSystemdServiceStats(dir); err != nil {
		t.Fatalf("optional CPU files should not fail collection: %v", err)
	}
}

func TestSystemdServiceRuntimeFilter(t *testing.T) {
	SetSystemdServiceFilter(nil)
	if !includeSystemdService("smbd.service") {
		t.Fatal("empty filter should include all services")
	}
	SetSystemdServiceFilter([]string{"nginx.service"})
	t.Cleanup(func() { SetSystemdServiceFilter(nil) })
	if !includeSystemdService("nginx.service") {
		t.Fatal("configured service was excluded")
	}
	if includeSystemdService("smbd.service") {
		t.Fatal("unconfigured service was included")
	}
}
