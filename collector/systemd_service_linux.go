// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0.

package collector

import (
	"bufio"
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
	root         string
	logger       log.Logger
	cpu          *prometheus.Desc
	cpuUser      *prometheus.Desc
	cpuSystem    *prometheus.Desc
	memory       *prometheus.Desc
	ioReadBytes  *prometheus.Desc
	ioWriteBytes *prometheus.Desc
	ioReadOps    *prometheus.Desc
	ioWriteOps   *prometheus.Desc
}

type systemdServiceStats struct {
	cpu, cpuUser, cpuSystem                  float64
	memory                                   float64
	readBytes, writeBytes, readOps, writeOps float64
}

func init() {
	registerCollector("systemd_service", defaultDisabled, NewSystemdServiceCollector)
}

// NewSystemdServiceCollector returns a collector for systemd service cgroup v2 metrics.
func NewSystemdServiceCollector(logger log.Logger) (Collector, error) {
	labels := []string{"service"}
	return &systemdServiceCollector{
		root:         filepath.Join(*sysPath, "fs/cgroup/system.slice"),
		logger:       logger,
		cpu:          prometheus.NewDesc("node_systemd_service_cpu_seconds_total", "Total CPU time consumed by the service cgroup.", labels, nil),
		cpuUser:      prometheus.NewDesc("node_systemd_service_cpu_user_seconds_total", "User CPU time consumed by the service cgroup.", labels, nil),
		cpuSystem:    prometheus.NewDesc("node_systemd_service_cpu_system_seconds_total", "System CPU time consumed by the service cgroup.", labels, nil),
		memory:       prometheus.NewDesc("node_systemd_service_memory_current_bytes", "Current memory used by the service cgroup.", labels, nil),
		ioReadBytes:  prometheus.NewDesc("node_systemd_service_io_read_bytes_total", "Bytes read by the service cgroup.", labels, nil),
		ioWriteBytes: prometheus.NewDesc("node_systemd_service_io_write_bytes_total", "Bytes written by the service cgroup.", labels, nil),
		ioReadOps:    prometheus.NewDesc("node_systemd_service_io_read_operations_total", "Read operations issued by the service cgroup.", labels, nil),
		ioWriteOps:   prometheus.NewDesc("node_systemd_service_io_write_operations_total", "Write operations issued by the service cgroup.", labels, nil),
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
		ch <- prometheus.MustNewConstMetric(c.memory, prometheus.GaugeValue, stats.memory, service)
		ch <- prometheus.MustNewConstMetric(c.ioReadBytes, prometheus.CounterValue, stats.readBytes, service)
		ch <- prometheus.MustNewConstMetric(c.ioWriteBytes, prometheus.CounterValue, stats.writeBytes, service)
		ch <- prometheus.MustNewConstMetric(c.ioReadOps, prometheus.CounterValue, stats.readOps, service)
		ch <- prometheus.MustNewConstMetric(c.ioWriteOps, prometheus.CounterValue, stats.writeOps, service)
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
	memory, err := readUintFromFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return stats, err
	}
	stats.memory = float64(memory)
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
