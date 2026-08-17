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
	files := map[string]string{
		"cpu.stat":       "usage_usec 2500000\nuser_usec 1500000\nsystem_usec 1000000\n",
		"memory.current": "4096\n",
		"io.stat":        "8:0 rbytes=100 wbytes=200 rios=3 wios=4\n8:16 rbytes=10 wbytes=20 rios=1 wios=2\n",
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
