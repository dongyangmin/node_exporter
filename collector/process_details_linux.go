// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0.

//go:build !noprocessdetails
// +build !noprocessdetails

package collector

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"github.com/alecthomas/kingpin/v2"
	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/client_golang/prometheus"
)

var (
	processDetailsNameInclude = kingpin.Flag(
		"collector.process-details.name-include",
		"Regexp of process names (the comm field) to include. An empty value matches no processes.",
	).Default("").String()
	processDetailsNameExclude = kingpin.Flag(
		"collector.process-details.name-exclude",
		"Regexp of process names (the comm field) to exclude. Exclude takes precedence over include.",
	).Default("").String()
	processDetailsExcludeKernelThreads = kingpin.Flag(
		"collector.process-details.exclude-kernel-threads",
		"Exclude Linux kernel threads by checking the PF_KTHREAD process flag.",
	).Default("false").Bool()
)

const processFlagKernelThread uint64 = 0x00200000

type processDetailsCollector struct {
	nameInclude          *regexp.Regexp
	nameExclude          *regexp.Regexp
	excludeKernelThreads bool
	logger               log.Logger
	cpu                  *prometheus.Desc
	memory               *prometheus.Desc
	virtualMem           *prometheus.Desc
	threads              *prometheus.Desc
	openFDs              *prometheus.Desc
	readBytes            *prometheus.Desc
	writeBytes           *prometheus.Desc
	startTime            *prometheus.Desc
	info                 *prometheus.Desc
}

func init() {
	registerCollector("process_details", defaultDisabled, NewProcessDetailsCollector)
}

// NewProcessDetailsCollector returns a collector exposing per-process Linux metrics.
func NewProcessDetailsCollector(logger log.Logger) (Collector, error) {
	if *processDetailsNameInclude == "" {
		return nil, fmt.Errorf("--collector.process-details.name-include must be set when process_details is enabled")
	}
	include, err := regexp.Compile(*processDetailsNameInclude)
	if err != nil {
		return nil, fmt.Errorf("invalid process name include pattern: %w", err)
	}
	var exclude *regexp.Regexp
	if *processDetailsNameExclude != "" {
		exclude, err = regexp.Compile(*processDetailsNameExclude)
		if err != nil {
			return nil, fmt.Errorf("invalid process name exclude pattern: %w", err)
		}
	}
	labels := []string{"pid", "name"}
	return &processDetailsCollector{
		nameInclude:          include,
		nameExclude:          exclude,
		excludeKernelThreads: *processDetailsExcludeKernelThreads,
		logger:               logger,
		cpu:                  prometheus.NewDesc("node_process_cpu_seconds_total", "Total user and system CPU time spent by the process.", labels, nil),
		memory:               prometheus.NewDesc("node_process_resident_memory_bytes", "Resident memory size of the process.", labels, nil),
		virtualMem:           prometheus.NewDesc("node_process_virtual_memory_bytes", "Virtual memory size of the process.", labels, nil),
		threads:              prometheus.NewDesc("node_process_threads", "Number of threads in the process.", labels, nil),
		openFDs:              prometheus.NewDesc("node_process_open_fds", "Number of open file descriptors of the process.", labels, nil),
		readBytes:            prometheus.NewDesc("node_process_read_bytes_total", "Bytes read from storage by the process.", labels, nil),
		writeBytes:           prometheus.NewDesc("node_process_write_bytes_total", "Bytes written to storage by the process.", labels, nil),
		startTime:            prometheus.NewDesc("node_process_start_time_seconds", "Process start time since Unix epoch.", labels, nil),
		info:                 prometheus.NewDesc("node_process_info", "Process identity information.", []string{"pid", "name", "ppid", "uid"}, nil),
	}, nil
}

func (c *processDetailsCollector) Update(ch chan<- prometheus.Metric) error {
	// The collector is registered at process startup so it can be enabled from
	// the UPK configuration page without restarting node_exporter. An empty
	// runtime whitelist keeps it dormant and avoids scanning /proc entirely.
	if !hasProcessDetailsFilter() {
		return nil
	}
	entries, err := os.ReadDir(*procPath)
	if err != nil {
		return fmt.Errorf("read procfs: %w", err)
	}
	bootTime, err := readBootTime(filepath.Join(*procPath, "stat"))
	if err != nil {
		return err
	}
	clockTicks := float64(100) // Linux USER_HZ used by /proc/[pid]/stat.
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || !entry.IsDir() {
			continue
		}
		stats, err := readProcessDetails(filepath.Join(*procPath, entry.Name()), clockTicks, bootTime)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
				level.Debug(c.logger).Log("msg", "process vanished or is inaccessible", "pid", pid, "err", err)
				continue
			}
			level.Debug(c.logger).Log("msg", "failed to read process", "pid", pid, "err", err)
			continue
		}
		if !c.includeProcess(stats) {
			continue
		}
		labels := []string{entry.Name(), stats.name}
		ch <- prometheus.MustNewConstMetric(c.cpu, prometheus.CounterValue, stats.cpuSeconds, labels...)
		ch <- prometheus.MustNewConstMetric(c.memory, prometheus.GaugeValue, stats.rssBytes, labels...)
		ch <- prometheus.MustNewConstMetric(c.virtualMem, prometheus.GaugeValue, stats.virtualBytes, labels...)
		ch <- prometheus.MustNewConstMetric(c.threads, prometheus.GaugeValue, stats.threads, labels...)
		ch <- prometheus.MustNewConstMetric(c.openFDs, prometheus.GaugeValue, stats.openFDs, labels...)
		ch <- prometheus.MustNewConstMetric(c.readBytes, prometheus.CounterValue, stats.readBytes, labels...)
		ch <- prometheus.MustNewConstMetric(c.writeBytes, prometheus.CounterValue, stats.writeBytes, labels...)
		ch <- prometheus.MustNewConstMetric(c.startTime, prometheus.GaugeValue, stats.startTime, labels...)
		ch <- prometheus.MustNewConstMetric(c.info, prometheus.GaugeValue, 1, entry.Name(), stats.name, stats.ppid, stats.uid)
	}
	return nil
}

func (c *processDetailsCollector) includeProcess(process processDetails) bool {
	if c.excludeKernelThreads && process.flags&processFlagKernelThread != 0 {
		return false
	}
	return includeRuntimeProcess(process.name) && c.nameInclude.MatchString(process.name) && (c.nameExclude == nil || !c.nameExclude.MatchString(process.name))
}

type processDetails struct {
	name, ppid, uid                                      string
	flags                                                uint64
	cpuSeconds, rssBytes, virtualBytes, threads, openFDs float64
	readBytes, writeBytes, startTime                     float64
}

func readProcessDetails(dir string, clockTicks, bootTime float64) (processDetails, error) {
	var result processDetails
	statBytes, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return result, err
	}
	stat := string(statBytes)
	left, right := strings.IndexByte(stat, '('), strings.LastIndex(stat, ") ")
	if left < 0 || right < 0 {
		return result, fmt.Errorf("invalid stat format")
	}
	result.name = stat[left+1 : right]
	fields := strings.Fields(stat[right+2:])
	if len(fields) < 22 {
		return result, fmt.Errorf("short stat record")
	}
	result.ppid = fields[1]
	result.flags, err = strconv.ParseUint(fields[6], 10, 64)
	if err != nil {
		return result, fmt.Errorf("parse process flags: %w", err)
	}
	values := make([]float64, 6)
	for i, field := range []string{fields[11], fields[12], fields[17], fields[19], fields[20], fields[21]} {
		values[i], err = strconv.ParseFloat(field, 64)
		if err != nil {
			return result, err
		}
	}
	utime, stime, threads, start, virtualMem, rssPages := values[0], values[1], values[2], values[3], values[4], values[5]
	result.cpuSeconds, result.threads = (utime+stime)/clockTicks, threads
	result.startTime, result.virtualBytes = bootTime+start/clockTicks, virtualMem
	result.rssBytes = rssPages * float64(os.Getpagesize())
	status, err := os.ReadFile(filepath.Join(dir, "status"))
	if err != nil {
		return result, err
	}
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "Uid:") {
			fields := strings.Fields(line)
			if len(fields) > 1 {
				result.uid = fields[1]
			}
		}
	}
	if fdEntries, fdErr := os.ReadDir(filepath.Join(dir, "fd")); fdErr == nil {
		result.openFDs = float64(len(fdEntries))
	}
	if ioBytes, ioErr := os.ReadFile(filepath.Join(dir, "io")); ioErr == nil {
		for _, line := range strings.Split(string(ioBytes), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				continue
			}
			value, parseErr := strconv.ParseFloat(fields[1], 64)
			if parseErr != nil {
				continue
			}
			switch fields[0] {
			case "read_bytes:":
				result.readBytes = value
			case "write_bytes:":
				result.writeBytes = value
			}
		}
	}
	return result, nil
}

func readBootTime(statPath string) (float64, error) {
	b, err := os.ReadFile(statPath)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "btime ") {
			return strconv.ParseFloat(strings.TrimSpace(strings.TrimPrefix(line, "btime ")), 64)
		}
	}
	return 0, fmt.Errorf("btime not found in %s", statPath)
}
