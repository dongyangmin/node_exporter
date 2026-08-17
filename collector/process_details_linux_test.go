// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0.

//go:build !noprocessdetails
// +build !noprocessdetails

package collector

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

func TestProcessDetailsNameFilters(t *testing.T) {
	SetProcessDetailsFilter([]string{"nginx", "kworker/0:1", "migration/0"})
	t.Cleanup(func() { SetProcessDetailsFilter(nil) })
	collector := &processDetailsCollector{
		nameInclude: regexp.MustCompile(".*"),
		nameExclude: regexp.MustCompile("^(kworker|migration)"),
	}
	tests := map[string]bool{
		"nginx":       true,
		"kworker/0:1": false,
		"migration/0": false,
	}
	for name, want := range tests {
		if got := collector.includeProcess(processDetails{name: name}); got != want {
			t.Errorf("includeProcess(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestProcessDetailsExcludeKernelThreads(t *testing.T) {
	SetProcessDetailsFilter([]string{"kworker", "worker"})
	t.Cleanup(func() { SetProcessDetailsFilter(nil) })
	collector := &processDetailsCollector{
		nameInclude:          regexp.MustCompile(".*"),
		excludeKernelThreads: true,
	}
	if collector.includeProcess(processDetails{name: "kworker", flags: processFlagKernelThread}) {
		t.Error("kernel thread was included")
	}
	if !collector.includeProcess(processDetails{name: "worker", flags: 0}) {
		t.Error("user process was excluded")
	}
}

func TestReadProcessDetails(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"stat":   "42 (worker pool) S 1 0 0 0 0 0 0 0 0 0 200 50 0 0 20 0 7 0 300 4096 2\n",
		"status": "Name:\tworker pool\nUid:\t1000\t1000\t1000\t1000\n",
		"io":     "read_bytes: 123\nwrite_bytes: 456\n",
	}
	for name, contents := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "fd"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "fd", "0"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := readProcessDetails(dir, 100, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if got.name != "worker pool" || got.ppid != "1" || got.uid != "1000" || got.flags != 0 {
		t.Fatalf("unexpected identity: %+v", got)
	}
	if got.cpuSeconds != 2.5 || got.threads != 7 || got.startTime != 1003 {
		t.Fatalf("unexpected stat values: %+v", got)
	}
	if got.virtualBytes != 4096 || got.rssBytes != 2*float64(os.Getpagesize()) {
		t.Fatalf("unexpected memory values: %+v", got)
	}
	if got.openFDs != 1 || got.readBytes != 123 || got.writeBytes != 456 {
		t.Fatalf("unexpected resource values: %+v", got)
	}
}

func TestReadBootTime(t *testing.T) {
	file := filepath.Join(t.TempDir(), "stat")
	if err := os.WriteFile(file, []byte("cpu 1 2 3\nbtime 1700000000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readBootTime(file)
	if err != nil || got != 1700000000 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestProcessDetailsDormantWithoutConfiguredNames(t *testing.T) {
	SetProcessDetailsFilter(nil)
	collector := &processDetailsCollector{}
	if err := collector.Update(make(chan prometheus.Metric)); err != nil {
		t.Fatalf("dormant collector returned error: %v", err)
	}
}
