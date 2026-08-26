// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0.

package collector

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/client_golang/prometheus"
)

type systemdServiceCollector struct {
	root                   string
	logger                 log.Logger
	cpu                    *prometheus.Desc
	cpuUser                *prometheus.Desc
	cpuSystem              *prometheus.Desc
	cpuSwitches            *prometheus.Desc
	cpuVoluntarySwitches   *prometheus.Desc
	cpuInvoluntarySwitches *prometheus.Desc
	cpuPSIAverage          *prometheus.Desc
	cpuPSISeconds          *prometheus.Desc
	memory                 *prometheus.Desc
	memoryStats            systemdServiceMemoryDescs
	memoryEvents           systemdServiceMemoryEventDescs
	memoryPSI              systemdServiceMemoryPSIDescs
	memoryUsage            systemdServiceMemoryUsageDescs
	ioReadBytes            *prometheus.Desc
	ioWriteBytes           *prometheus.Desc
	ioReadOps              *prometheus.Desc
	ioWriteOps             *prometheus.Desc
	processIO              map[string]*prometheus.Desc
}

type systemdServiceStats struct {
	cpu, cpuUser, cpuSystem                  float64
	cpuSwitches, cpuVoluntarySwitches        float64
	cpuInvoluntarySwitches                   float64
	cpuPSI                                   map[string]systemdServicePSI
	memory                                   float64
	memoryStats                              map[string]float64
	memoryEvents                             map[string]float64
	memoryPSI                                map[string]systemdServicePSI
	swapCurrent                              float64
	swapCurrentAvailable                     bool
	readBytes, writeBytes, readOps, writeOps float64
	processIO                                map[string]float64
}

type systemdServicePSI struct {
	avg10, avg60, avg300 float64
	totalSeconds         float64
}

func init() {
	registerCollector("systemd_service", defaultDisabled, NewSystemdServiceCollector)
}

// NewSystemdServiceCollector returns a collector for systemd service cgroup v2 metrics.
func NewSystemdServiceCollector(logger log.Logger) (Collector, error) {
	labels := []string{"service"}
	return &systemdServiceCollector{
		root:                   filepath.Join(*sysPath, "fs/cgroup/system.slice"),
		logger:                 logger,
		cpu:                    prometheus.NewDesc("node_systemd_service_cpu_seconds_total", "Total CPU time consumed by the service cgroup.", labels, nil),
		cpuUser:                prometheus.NewDesc("node_systemd_service_cpu_user_seconds_total", "User CPU time consumed by the service cgroup.", labels, nil),
		cpuSystem:              prometheus.NewDesc("node_systemd_service_cpu_system_seconds_total", "System CPU time consumed by the service cgroup.", labels, nil),
		cpuSwitches:            prometheus.NewDesc("node_systemd_service_cpu_nr_switches_total", "Total context switches performed by tasks currently in the service cgroup.", labels, nil),
		cpuVoluntarySwitches:   prometheus.NewDesc("node_systemd_service_cpu_nr_voluntary_switches_total", "Total voluntary context switches performed by tasks currently in the service cgroup.", labels, nil),
		cpuInvoluntarySwitches: prometheus.NewDesc("node_systemd_service_cpu_nr_involuntary_switches_total", "Total involuntary context switches performed by tasks currently in the service cgroup.", labels, nil),
		cpuPSIAverage:          prometheus.NewDesc("node_systemd_service_cpu_psi_average", "CPU pressure stall average for the service cgroup.", []string{"service", "type", "period"}, nil),
		cpuPSISeconds:          prometheus.NewDesc("node_systemd_service_cpu_psi_seconds_total", "Total CPU pressure stall time for the service cgroup.", []string{"service", "type"}, nil),
		memory:                 prometheus.NewDesc("node_systemd_service_memory_current_bytes", "Current memory used by the service cgroup.", labels, nil),
		memoryStats:            newSystemdServiceMemoryDescs(labels),
		memoryEvents:           newSystemdServiceMemoryEventDescs(labels),
		memoryPSI:              newSystemdServiceMemoryPSIDescs(),
		memoryUsage:            newSystemdServiceMemoryUsageDescs(labels),
		ioReadBytes:            prometheus.NewDesc("node_systemd_service_io_read_bytes_total", "Bytes read by the service cgroup.", labels, nil),
		ioWriteBytes:           prometheus.NewDesc("node_systemd_service_io_write_bytes_total", "Bytes written by the service cgroup.", labels, nil),
		ioReadOps:              prometheus.NewDesc("node_systemd_service_io_read_operations_total", "Read operations issued by the service cgroup.", labels, nil),
		ioWriteOps:             prometheus.NewDesc("node_systemd_service_io_write_operations_total", "Write operations issued by the service cgroup.", labels, nil),
		processIO: map[string]*prometheus.Desc{
			"rchar":                 prometheus.NewDesc("node_systemd_service_process_io_rchar_bytes_total", "Bytes passed to read-like system calls by processes in the service.", labels, nil),
			"wchar":                 prometheus.NewDesc("node_systemd_service_process_io_wchar_bytes_total", "Bytes passed to write-like system calls by processes in the service.", labels, nil),
			"syscr":                 prometheus.NewDesc("node_systemd_service_process_io_read_syscalls_total", "Read-like system calls made by processes in the service.", labels, nil),
			"syscw":                 prometheus.NewDesc("node_systemd_service_process_io_write_syscalls_total", "Write-like system calls made by processes in the service.", labels, nil),
			"read_bytes":            prometheus.NewDesc("node_systemd_service_process_io_read_bytes_total", "Bytes fetched from storage by processes in the service.", labels, nil),
			"write_bytes":           prometheus.NewDesc("node_systemd_service_process_io_write_bytes_total", "Bytes sent to storage by processes in the service.", labels, nil),
			"cancelled_write_bytes": prometheus.NewDesc("node_systemd_service_process_io_cancelled_write_bytes_total", "Bytes whose pending writes were cancelled by processes in the service.", labels, nil),
		},
	}, nil
}

func (c *systemdServiceCollector) Update(ch chan<- prometheus.Metric) error {
	if _, err := os.Stat(c.root); err != nil {
		return fmt.Errorf("access systemd service cgroup root %q: %w", c.root, err)
	}
	return filepath.WalkDir(c.root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			level.Debug(c.logger).Log("msg", "cannot access cgroup path", "path", path, "err", walkErr)
			return nil
		}
		if !entry.IsDir() || !strings.HasSuffix(entry.Name(), ".service") {
			return nil
		}
		if !includeSystemdService(entry.Name()) {
			return filepath.SkipDir
		}
		stats, err := readSystemdServiceStats(path)
		if err != nil {
			level.Debug(c.logger).Log("msg", "cannot read service cgroup", "service", entry.Name(), "err", err)
			return nil
		}
		service := entry.Name()
		ch <- prometheus.MustNewConstMetric(c.cpu, prometheus.CounterValue, stats.cpu, service)
		ch <- prometheus.MustNewConstMetric(c.cpuUser, prometheus.CounterValue, stats.cpuUser, service)
		ch <- prometheus.MustNewConstMetric(c.cpuSystem, prometheus.CounterValue, stats.cpuSystem, service)
		ch <- prometheus.MustNewConstMetric(c.cpuSwitches, prometheus.CounterValue, stats.cpuSwitches, service)
		ch <- prometheus.MustNewConstMetric(c.cpuVoluntarySwitches, prometheus.CounterValue, stats.cpuVoluntarySwitches, service)
		ch <- prometheus.MustNewConstMetric(c.cpuInvoluntarySwitches, prometheus.CounterValue, stats.cpuInvoluntarySwitches, service)
		for pressureType, psi := range stats.cpuPSI {
			ch <- prometheus.MustNewConstMetric(c.cpuPSIAverage, prometheus.GaugeValue, psi.avg10, service, pressureType, "avg10")
			ch <- prometheus.MustNewConstMetric(c.cpuPSIAverage, prometheus.GaugeValue, psi.avg60, service, pressureType, "avg60")
			ch <- prometheus.MustNewConstMetric(c.cpuPSIAverage, prometheus.GaugeValue, psi.avg300, service, pressureType, "avg300")
			ch <- prometheus.MustNewConstMetric(c.cpuPSISeconds, prometheus.CounterValue, psi.totalSeconds, service, pressureType)
		}
		ch <- prometheus.MustNewConstMetric(c.memory, prometheus.GaugeValue, stats.memory, service)
		c.memoryStats.collect(ch, service, stats.memoryStats)
		c.memoryEvents.collect(ch, service, stats.memoryEvents)
		c.memoryPSI.collect(ch, service, stats.memoryPSI)
		if stats.swapCurrentAvailable {
			ch <- prometheus.MustNewConstMetric(c.memoryUsage.swapCurrent, prometheus.GaugeValue, stats.swapCurrent, service)
		}
		ch <- prometheus.MustNewConstMetric(c.ioReadBytes, prometheus.CounterValue, stats.readBytes, service)
		ch <- prometheus.MustNewConstMetric(c.ioWriteBytes, prometheus.CounterValue, stats.writeBytes, service)
		ch <- prometheus.MustNewConstMetric(c.ioReadOps, prometheus.CounterValue, stats.readOps, service)
		ch <- prometheus.MustNewConstMetric(c.ioWriteOps, prometheus.CounterValue, stats.writeOps, service)
		for name, desc := range c.processIO {
			ch <- prometheus.MustNewConstMetric(desc, prometheus.CounterValue, stats.processIO[name], service)
		}
		return filepath.SkipDir
	})
}

func readSystemdServiceStats(dir string) (systemdServiceStats, error) {
	var stats systemdServiceStats
	cpuValues, err := readCgroupKeyValues(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return stats, err
	}
	stats.cpu = float64(cpuValues["usage_usec"]) / 1e6
	stats.cpuUser = float64(cpuValues["user_usec"]) / 1e6
	stats.cpuSystem = float64(cpuValues["system_usec"]) / 1e6
	stats.cpuSwitches, stats.cpuVoluntarySwitches, stats.cpuInvoluntarySwitches = readSystemdServiceContextSwitches(dir)
	stats.processIO = readSystemdServiceProcessIO(dir)
	stats.cpuPSI, err = readSystemdServicePSI(filepath.Join(dir, "cpu.pressure"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return stats, err
	}
	memory, err := readUintFromFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return stats, err
	}
	stats.memory = float64(memory)
	stats.swapCurrent, stats.swapCurrentAvailable, err = readOptionalUintFromFile(filepath.Join(dir, "memory.swap.current"))
	if err != nil {
		return stats, err
	}
	stats.memoryStats, err = readSystemdServiceMemoryStats(filepath.Join(dir, "memory.stat"))
	if err != nil {
		return stats, err
	}
	stats.memoryEvents, err = readSystemdServiceMemoryEvents(filepath.Join(dir, "memory.events"))
	if err != nil {
		return stats, err
	}
	stats.memoryPSI, err = readSystemdServicePSI(filepath.Join(dir, "memory.pressure"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return stats, err
	}
	ioFile, err := os.Open(filepath.Join(dir, "io.stat"))
	if err != nil {
		return stats, err
	}
	defer ioFile.Close()
	scanner := bufio.NewScanner(ioFile)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		for _, field := range fields[1:] {
			parts := strings.SplitN(field, "=", 2)
			if len(parts) != 2 {
				continue
			}
			value, parseErr := strconv.ParseUint(parts[1], 10, 64)
			if parseErr != nil {
				return stats, fmt.Errorf("parse io.stat field %q: %w", field, parseErr)
			}
			switch parts[0] {
			case "rbytes":
				stats.readBytes += float64(value)
			case "wbytes":
				stats.writeBytes += float64(value)
			case "rios":
				stats.readOps += float64(value)
			case "wios":
				stats.writeOps += float64(value)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return stats, err
	}
	return stats, nil
}

var systemdServiceProcessIOFields = map[string]struct{}{
	"rchar": {}, "wchar": {}, "syscr": {}, "syscw": {},
	"read_bytes": {}, "write_bytes": {}, "cancelled_write_bytes": {},
}

func readSystemdServiceProcessIO(dir string) map[string]float64 {
	totals := make(map[string]float64, len(systemdServiceProcessIOFields))
	procs, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return totals
	}
	for _, pid := range strings.Fields(string(procs)) {
		values, err := readProcIO(filepath.Join(*procPath, pid, "io"))
		if err != nil { // Processes may exit or move between cgroups while being collected.
			continue
		}
		for name, value := range values {
			totals[name] += float64(value)
		}
	}
	return totals
}

func readProcIO(path string) (map[string]uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	values := make(map[string]uint64, len(systemdServiceProcessIOFields))
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		parts := strings.SplitN(scanner.Text(), ":", 2)
		if len(parts) != 2 {
			continue
		}
		name := strings.TrimSpace(parts[0])
		if _, ok := systemdServiceProcessIOFields[name]; !ok {
			continue
		}
		value, err := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse /proc io field %s: %w", name, err)
		}
		values[name] = value
	}
	return values, scanner.Err()
}

func readSystemdServiceContextSwitches(dir string) (total, voluntary, involuntary float64) {
	tasksPath := filepath.Join(dir, "cgroup.threads")
	tasks, err := os.ReadFile(tasksPath)
	if errors.Is(err, os.ErrNotExist) {
		tasks, err = os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	}
	if err != nil {
		return 0, 0, 0
	}
	for _, task := range strings.Fields(string(tasks)) {
		values, err := readProcSchedContextSwitches(filepath.Join(*procPath, task, "sched"))
		if err != nil { // Tasks may exit or move between cgroups while being collected.
			continue
		}
		total += float64(values["nr_switches"])
		voluntary += float64(values["nr_voluntary_switches"])
		involuntary += float64(values["nr_involuntary_switches"])
	}
	return total, voluntary, involuntary
}

func readProcSchedContextSwitches(path string) (map[string]uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	values := make(map[string]uint64)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		parts := strings.SplitN(scanner.Text(), ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.TrimSpace(parts[0])
		if key != "nr_switches" && key != "nr_voluntary_switches" && key != "nr_involuntary_switches" {
			continue
		}
		value, err := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", key, err)
		}
		values[key] = value
	}
	return values, scanner.Err()
}

func readSystemdServicePSI(path string) (map[string]systemdServicePSI, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	result := make(map[string]systemdServicePSI)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 || (fields[0] != "some" && fields[0] != "full") {
			continue
		}
		var psi systemdServicePSI
		for _, field := range fields[1:] {
			parts := strings.SplitN(field, "=", 2)
			if len(parts) != 2 {
				continue
			}
			value, err := strconv.ParseFloat(parts[1], 64)
			if err != nil {
				return nil, fmt.Errorf("parse pressure field %q: %w", field, err)
			}
			switch parts[0] {
			case "avg10":
				psi.avg10 = value
			case "avg60":
				psi.avg60 = value
			case "avg300":
				psi.avg300 = value
			case "total":
				psi.totalSeconds = value / 1e6
			}
		}
		result[fields[0]] = psi
	}
	return result, scanner.Err()
}

func readCgroupKeyValues(path string) (map[string]uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	values := make(map[string]uint64)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 2 {
			continue
		}
		value, err := strconv.ParseUint(fields[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", fields[0], err)
		}
		values[fields[0]] = value
	}
	return values, scanner.Err()
}
