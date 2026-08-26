// Copyright 2026 The Prometheus Authors
// Licensed under the Apache License, Version 2.0.

package collector

import (
	"errors"
	"os"

	"github.com/prometheus/client_golang/prometheus"
)

type systemdServiceMemoryMetric struct {
	desc      *prometheus.Desc
	valueType prometheus.ValueType
}

type systemdServiceMemoryDescs map[string]systemdServiceMemoryMetric

type systemdServiceMemoryEventDescs map[string]*prometheus.Desc

type systemdServiceMemoryPSIDescs struct {
	average *prometheus.Desc
	seconds *prometheus.Desc
}

type systemdServiceMemoryUsageDescs struct {
	swapCurrent *prometheus.Desc
}

func newSystemdServiceMemoryDescs(labels []string) systemdServiceMemoryDescs {
	return systemdServiceMemoryDescs{
		"anon":           {prometheus.NewDesc("node_systemd_service_memory_anon_bytes", "Anonymous memory used by the service cgroup.", labels, nil), prometheus.GaugeValue},
		"file":           {prometheus.NewDesc("node_systemd_service_memory_file_bytes", "Filesystem cache memory used by the service cgroup.", labels, nil), prometheus.GaugeValue},
		"active_file":    {prometheus.NewDesc("node_systemd_service_memory_active_file_bytes", "Active filesystem cache memory used by the service cgroup.", labels, nil), prometheus.GaugeValue},
		"inactive_file":  {prometheus.NewDesc("node_systemd_service_memory_inactive_file_bytes", "Inactive filesystem cache memory used by the service cgroup.", labels, nil), prometheus.GaugeValue},
		"pgscan":         {prometheus.NewDesc("node_systemd_service_memory_pgscan_total", "Pages scanned for reclaim by the service cgroup.", labels, nil), prometheus.CounterValue},
		"pgscan_direct":  {prometheus.NewDesc("node_systemd_service_memory_pgscan_direct_total", "Pages scanned for direct reclaim by the service cgroup.", labels, nil), prometheus.CounterValue},
		"pgsteal":        {prometheus.NewDesc("node_systemd_service_memory_pgsteal_total", "Pages reclaimed by the service cgroup.", labels, nil), prometheus.CounterValue},
		"pgsteal_direct": {prometheus.NewDesc("node_systemd_service_memory_pgsteal_direct_total", "Pages reclaimed by direct reclaim for the service cgroup.", labels, nil), prometheus.CounterValue},
		"pgscan_kswapd":  {prometheus.NewDesc("node_systemd_service_memory_pgscan_kswapd_total", "Pages scanned by kswapd for the service cgroup.", labels, nil), prometheus.CounterValue},
		"pgsteal_kswapd": {prometheus.NewDesc("node_systemd_service_memory_pgsteal_kswapd_total", "Pages reclaimed by kswapd for the service cgroup.", labels, nil), prometheus.CounterValue},
		"pgfault":        {prometheus.NewDesc("node_systemd_service_memory_pgfault_total", "Page faults incurred by the service cgroup.", labels, nil), prometheus.CounterValue},
		"pgmajfault":     {prometheus.NewDesc("node_systemd_service_memory_pgmajfault_total", "Major page faults incurred by the service cgroup.", labels, nil), prometheus.CounterValue},
	}
}

func newSystemdServiceMemoryEventDescs(labels []string) systemdServiceMemoryEventDescs {
	return systemdServiceMemoryEventDescs{
		"low":            prometheus.NewDesc("node_systemd_service_memory_events_low_total", "Times the service cgroup was reclaimed despite being below its memory.low boundary.", labels, nil),
		"high":           prometheus.NewDesc("node_systemd_service_memory_events_high_total", "Times processes in the service cgroup were throttled and forced into direct reclaim after exceeding memory.high.", labels, nil),
		"max":            prometheus.NewDesc("node_systemd_service_memory_events_max_total", "Times the service cgroup was about to exceed its memory.max boundary.", labels, nil),
		"oom":            prometheus.NewDesc("node_systemd_service_memory_events_oom_total", "Times the service cgroup reached its memory limit and an allocation was about to fail.", labels, nil),
		"oom_kill":       prometheus.NewDesc("node_systemd_service_memory_events_oom_kill_total", "Processes in the service cgroup killed by an OOM killer.", labels, nil),
		"oom_group_kill": prometheus.NewDesc("node_systemd_service_memory_events_oom_group_kill_total", "Group OOM kills in the service cgroup.", labels, nil),
	}
}

func newSystemdServiceMemoryPSIDescs() systemdServiceMemoryPSIDescs {
	return systemdServiceMemoryPSIDescs{
		average: prometheus.NewDesc("node_systemd_service_memory_psi_average", "Memory pressure stall average percentage for the service cgroup.", []string{"service", "type", "period"}, nil),
		seconds: prometheus.NewDesc("node_systemd_service_memory_psi_seconds_total", "Total memory pressure stall time for the service cgroup.", []string{"service", "type"}, nil),
	}
}

func newSystemdServiceMemoryUsageDescs(labels []string) systemdServiceMemoryUsageDescs {
	return systemdServiceMemoryUsageDescs{
		swapCurrent: prometheus.NewDesc("node_systemd_service_memory_swap_current_bytes", "Current swap usage of the service cgroup.", labels, nil),
	}
}

func (descs systemdServiceMemoryDescs) collect(ch chan<- prometheus.Metric, service string, stats map[string]float64) {
	for name, metric := range descs {
		value, ok := stats[name]
		if !ok {
			continue
		}
		ch <- prometheus.MustNewConstMetric(metric.desc, metric.valueType, value, service)
	}
}

func (descs systemdServiceMemoryEventDescs) collect(ch chan<- prometheus.Metric, service string, events map[string]float64) {
	for name, desc := range descs {
		value, ok := events[name]
		if !ok {
			continue
		}
		ch <- prometheus.MustNewConstMetric(desc, prometheus.CounterValue, value, service)
	}
}

func (descs systemdServiceMemoryPSIDescs) collect(ch chan<- prometheus.Metric, service string, pressure map[string]systemdServicePSI) {
	for pressureType, psi := range pressure {
		ch <- prometheus.MustNewConstMetric(descs.average, prometheus.GaugeValue, psi.avg10, service, pressureType, "avg10")
		ch <- prometheus.MustNewConstMetric(descs.average, prometheus.GaugeValue, psi.avg60, service, pressureType, "avg60")
		ch <- prometheus.MustNewConstMetric(descs.average, prometheus.GaugeValue, psi.avg300, service, pressureType, "avg300")
		ch <- prometheus.MustNewConstMetric(descs.seconds, prometheus.CounterValue, psi.totalSeconds, service, pressureType)
	}
}

func readSystemdServiceMemoryStats(path string) (map[string]float64, error) {
	values, err := readCgroupKeyValues(path)
	if err != nil {
		return nil, err
	}
	stats := make(map[string]float64, len(values))
	for name, value := range values {
		stats[name] = float64(value)
	}
	return stats, nil
}

func readSystemdServiceMemoryEvents(path string) (map[string]float64, error) {
	values, err := readCgroupKeyValues(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	events := make(map[string]float64, len(values))
	for name, value := range values {
		events[name] = float64(value)
	}
	return events, nil
}

func readOptionalUintFromFile(path string) (float64, bool, error) {
	value, err := readUintFromFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	return float64(value), err == nil, err
}
