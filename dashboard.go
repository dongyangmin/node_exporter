package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/node_exporter/collector"
)

type dashboardPoint struct {
	Time int64              `json:"time"`
	Data map[string]float64 `json:"data"`
}

type dashboardSampler struct {
	mu      sync.RWMutex
	points  []dashboardPoint
	lastRaw map[string]float64
	lastAt  time.Time
	handler http.Handler
	storage *dashboardStorage
}

func newDashboardSampler(handler http.Handler) *dashboardSampler {
	storage, err := newDashboardStorage()
	if err != nil {
		root := nodeExporterDataRoot()
		storage = &dashboardStorage{configPath: filepath.Join(root, "config.json"), dir: filepath.Join(root, "db"), lastError: err.Error()}
		storage.dbPath = filepath.Join(storage.dir, "history.db")
	}
	status := storage.status()
	collector.SetSystemdServiceFilter(status.BusinessServices)
	collector.SetProcessDetailsFilter(status.Processes)
	return &dashboardSampler{handler: handler, lastRaw: make(map[string]float64), storage: storage}
}

func (s *dashboardSampler) run() {
	s.sample()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		s.sample()
	}
}

func (s *dashboardSampler) sample() {
	recorder := httptest.NewRecorder()
	s.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		return
	}
	families, err := new(expfmt.TextParser).TextToMetricFamilies(recorder.Body)
	if err != nil {
		return
	}
	now := time.Now()
	raw := flattenMetrics(families)
	data := deriveDashboardData(raw, s.lastRaw, now.Sub(s.lastAt).Seconds())
	point := dashboardPoint{Time: now.UnixMilli(), Data: data}
	s.mu.Lock()
	s.lastRaw, s.lastAt = raw, now
	s.points = append(s.points, point)
	cutoff := now.Add(-6 * time.Hour).UnixMilli()
	first := sort.Search(len(s.points), func(i int) bool { return s.points[i].Time >= cutoff })
	if first > 0 {
		s.points = append([]dashboardPoint(nil), s.points[first:]...)
	}
	s.mu.Unlock()
	if s.storage != nil {
		s.storage.write(point)
		if now.Hour() == 3 && now.Minute() == 0 {
			s.storage.pruneBefore(now.Add(-30 * 24 * time.Hour))
		}
	}
}

func flattenMetrics(families map[string]*dto.MetricFamily) map[string]float64 {
	out := make(map[string]float64)
	for name, family := range families {
		for _, metric := range family.Metric {
			labels := make([]string, 0, len(metric.Label))
			for _, label := range metric.Label {
				labels = append(labels, label.GetName()+"="+label.GetValue())
			}
			sort.Strings(labels)
			key := name
			if len(labels) > 0 {
				key += "{" + strings.Join(labels, ",") + "}"
			}
			switch {
			case metric.Gauge != nil:
				out[key] = metric.Gauge.GetValue()
			case metric.Counter != nil:
				out[key] = metric.Counter.GetValue()
			case metric.Untyped != nil:
				out[key] = metric.Untyped.GetValue()
			}
		}
	}
	return out
}

func deriveDashboardData(raw, previous map[string]float64, elapsed float64) map[string]float64 {
	data := make(map[string]float64)
	data["load1"] = raw["node_load1"]
	data["load5"] = raw["node_load5"]
	data["load15"] = raw["node_load15"]
	memTotal, memFree := raw["node_memory_MemTotal_bytes"], raw["node_memory_MemAvailable_bytes"]
	if memTotal > 0 {
		data["memory"] = 100 * (memTotal - memFree) / memTotal
	}
	var cpuTotal, cpuIdle, diskRead, diskWrite, netReceive, netTransmit float64
	for key, value := range raw {
		switch {
		case strings.HasPrefix(key, "node_cpu_seconds_total{"):
			delta := counterDelta(value, previous[key])
			cpuTotal += delta
			if strings.Contains(key, "mode=idle") || strings.Contains(key, "mode=iowait") {
				cpuIdle += delta
			}
		case strings.HasPrefix(key, "node_disk_read_bytes_total{"):
			delta := counterDelta(value, previous[key])
			diskRead += delta
			device := labelValue(key, "device")
			if dashboardDisk(device) {
				setRate(data, "diskRead."+device, delta, elapsed, previous)
			}
		case strings.HasPrefix(key, "node_disk_written_bytes_total{"):
			delta := counterDelta(value, previous[key])
			diskWrite += delta
			device := labelValue(key, "device")
			if dashboardDisk(device) {
				setRate(data, "diskWrite."+device, delta, elapsed, previous)
			}
		case strings.HasPrefix(key, "node_disk_reads_completed_total{"):
			device := labelValue(key, "device")
			if dashboardDisk(device) {
				setRate(data, "diskReadIOPS."+device, counterDelta(value, previous[key]), elapsed, previous)
			}
		case strings.HasPrefix(key, "node_disk_writes_completed_total{"):
			device := labelValue(key, "device")
			if dashboardDisk(device) {
				setRate(data, "diskWriteIOPS."+device, counterDelta(value, previous[key]), elapsed, previous)
			}
		case strings.HasPrefix(key, "node_network_receive_bytes_total{") && !strings.Contains(key, "device=lo"):
			netReceive += counterDelta(value, previous[key])
		case strings.HasPrefix(key, "node_network_transmit_bytes_total{") && !strings.Contains(key, "device=lo"):
			netTransmit += counterDelta(value, previous[key])
		case strings.HasPrefix(key, "node_systemd_service_cpu_seconds_total{"):
			setRate(data, "serviceCPU."+labelValue(key, "service"), counterDelta(value, previous[key]), elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_memory_current_bytes{"):
			data["serviceMemory."+labelValue(key, "service")] = value
		case strings.HasPrefix(key, "node_systemd_service_io_read_bytes_total{"):
			setRate(data, "serviceRead."+labelValue(key, "service"), counterDelta(value, previous[key]), elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_io_write_bytes_total{"):
			setRate(data, "serviceWrite."+labelValue(key, "service"), counterDelta(value, previous[key]), elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_io_read_operations_total{"):
			setRate(data, "serviceReadIOPS."+labelValue(key, "service"), counterDelta(value, previous[key]), elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_io_write_operations_total{"):
			setRate(data, "serviceWriteIOPS."+labelValue(key, "service"), counterDelta(value, previous[key]), elapsed, previous)
		}
	}
	if cpuTotal > 0 {
		data["cpu"] = 100 * (cpuTotal - cpuIdle) / cpuTotal
	}
	if elapsed > 0 && len(previous) > 0 {
		data["diskRead"], data["diskWrite"] = diskRead/elapsed, diskWrite/elapsed
		data["netReceive"], data["netTransmit"] = netReceive/elapsed, netTransmit/elapsed
	}
	return data
}

func setRate(data map[string]float64, key string, delta, elapsed float64, previous map[string]float64) {
	if key == "" || strings.HasSuffix(key, ".") || elapsed <= 0 || len(previous) == 0 {
		return
	}
	data[key] = delta / elapsed
}

func labelValue(key, name string) string {
	start := strings.IndexByte(key, '{')
	end := strings.LastIndexByte(key, '}')
	if start < 0 || end <= start {
		return ""
	}
	for _, label := range strings.Split(key[start+1:end], ",") {
		parts := strings.SplitN(label, "=", 2)
		if len(parts) == 2 && parts[0] == name {
			return parts[1]
		}
	}
	return ""
}

func dashboardDisk(device string) bool {
	return strings.HasPrefix(device, "sd") || strings.HasPrefix(device, "nvme")
}

func counterDelta(value, old float64) float64 {
	if value >= old && old != 0 {
		return value - old
	}
	return 0
}

func (s *dashboardSampler) serveHistory(w http.ResponseWriter, r *http.Request) {
	seconds, _ := strconv.Atoi(r.URL.Query().Get("seconds"))
	if seconds <= 0 || seconds > 30*86400 {
		seconds = 3600
	}
	cutoff := time.Now().Add(-time.Duration(seconds) * time.Second).UnixMilli()
	var diskPoints []dashboardPoint
	var diskErr error
	if s.storage != nil {
		diskPoints, diskErr = s.storage.readSince(cutoff)
	}
	merged := make(map[int64]dashboardPoint, len(diskPoints)+len(s.points))
	for _, point := range diskPoints {
		merged[point.Time] = point
	}
	s.mu.RLock()
	points := make([]dashboardPoint, 0, len(s.points)+len(diskPoints))
	for _, point := range s.points {
		if point.Time >= cutoff {
			merged[point.Time] = point
		}
	}
	s.mu.RUnlock()
	for _, point := range merged {
		points = append(points, point)
	}
	sort.Slice(points, func(i, j int) bool { return points[i].Time < points[j].Time })
	if len(points) > 1200 {
		step := float64(len(points)-1) / 1199
		reduced := make([]dashboardPoint, 0, 1200)
		for i := 0; i < 1199; i++ {
			reduced = append(reduced, points[int(float64(i)*step)])
		}
		reduced = append(reduced, points[len(points)-1])
		points = reduced
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	response := map[string]any{"points": points}
	if diskErr != nil {
		response["storage_error"] = diskErr.Error()
	}
	_ = json.NewEncoder(w).Encode(response)
}

func (s *dashboardSampler) serveConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if s.storage == nil {
		http.Error(w, "storage unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(s.storage.status())
		return
	}
	if r.Method != http.MethodPut {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var request dashboardConfig
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := validateDashboardConfig(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.storage.updateConfig(request); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	collector.SetSystemdServiceFilter(request.BusinessServices)
	collector.SetProcessDetailsFilter(request.Processes)
	_ = json.NewEncoder(w).Encode(s.storage.status())
}

func validateDashboardConfig(cfg *dashboardConfig) error {
	cfg.PrometheusRegisterURL = strings.TrimSpace(cfg.PrometheusRegisterURL)
	if cfg.PrometheusRegisterURL != "" {
		u, err := url.ParseRequestURI(cfg.PrometheusRegisterURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("中心 Prometheus 注册服务地址必须是有效的 HTTP 或 HTTPS URL")
		}
	}
	if len(cfg.BusinessServices) > 10 {
		return fmt.Errorf("最多只能配置 10 个业务")
	}
	if len(cfg.Processes) > 10 {
		return fmt.Errorf("最多只能配置 10 个进程")
	}
	seenBusiness := map[string]struct{}{}
	for i, name := range cfg.BusinessServices {
		name = strings.TrimSpace(name)
		if name == "" || strings.ContainsAny(name, "/\\\x00\r\n") {
			return fmt.Errorf("无效的业务名称 %q", name)
		}
		if !strings.HasSuffix(name, ".service") {
			name += ".service"
		}
		if _, ok := seenBusiness[name]; ok {
			return fmt.Errorf("重复的业务名称 %q", name)
		}
		seenBusiness[name] = struct{}{}
		cfg.BusinessServices[i] = name
	}
	seenProcesses := map[string]struct{}{}
	for i, name := range cfg.Processes {
		name = strings.TrimSpace(name)
		if name == "" || len(name) > 15 || strings.ContainsAny(name, "/\\\x00\r\n") {
			return fmt.Errorf("进程名称必须是 /proc/<pid>/comm 中 1 到 15 个字符的名称")
		}
		if _, ok := seenProcesses[name]; ok {
			return fmt.Errorf("重复的进程名称 %q", name)
		}
		seenProcesses[name] = struct{}{}
		cfg.Processes[i] = name
	}
	return nil
}

func finite(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}
