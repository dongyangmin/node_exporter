package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/node_exporter/collector"
)

const (
	dashboardDefaultHistory = 15 * time.Minute
	dashboardMemoryHistory  = 15 * time.Minute
	dashboardDiskHistory    = 15 * 24 * time.Hour
	dashboardHistoryPoints  = 100
	dashboardShortPoints    = int(dashboardMemoryHistory / (5 * time.Second))
	dashboardHistoryQueries = 3
)

type dashboardPoint struct {
	Time int64              `json:"time"`
	Data map[string]float64 `json:"data"`
}

type dashboardSeriesValues struct {
	key    string
	points []dashboardPoint
}

func (s dashboardSeriesValues) MarshalJSON() ([]byte, error) {
	buffer := bytes.NewBuffer(make([]byte, 0, len(s.points)*12))
	buffer.WriteByte('[')
	for i, point := range s.points {
		if i > 0 {
			buffer.WriteByte(',')
		}
		value, ok := point.Data[s.key]
		if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
			buffer.WriteString("null")
			continue
		}
		buffer.Write(strconv.AppendFloat(nil, value, 'g', -1, 64))
	}
	buffer.WriteByte(']')
	return buffer.Bytes(), nil
}

type dashboardHistoryResponse struct {
	Times          []int64                          `json:"times"`
	Series         map[string]dashboardSeriesValues `json:"series"`
	From           int64                            `json:"from"`
	To             int64                            `json:"to"`
	StorageEnabled bool                             `json:"storage_enabled"`
	StorageError   string                           `json:"storage_error,omitempty"`
}

type dashboardSampler struct {
	mu       sync.RWMutex
	points   []dashboardPoint
	lastRaw  map[string]float64
	lastAt   time.Time
	handler  http.Handler
	gatherer prometheus.Gatherer
	publish  func([]*dto.MetricFamily) error
	storage  *dashboardStorage
	// historyQueries bounds the number of simultaneous SQLite history reads.
	historyQueries chan struct{}
}

func newDashboardSampler(metricsHTTPHandler http.Handler) *dashboardSampler {
	storage, err := newDashboardStorage()
	if err != nil {
		root := nodeExporterDataRoot()
		storage = &dashboardStorage{configPath: filepath.Join(root, "config.json"), dir: filepath.Join(root, "db"), lastError: err.Error()}
		storage.dbPath = filepath.Join(storage.dir, "history.db")
	}
	status := storage.status()
	collector.SetSystemdServiceFilter(status.BusinessServices)
	collector.SetProcessDetailsFilter(status.Processes)
	sampler := &dashboardSampler{
		handler:        metricsHTTPHandler,
		lastRaw:        make(map[string]float64),
		storage:        storage,
		historyQueries: make(chan struct{}, dashboardHistoryQueries),
	}
	if metricsHandler, ok := metricsHTTPHandler.(*handler); ok {
		sampler.gatherer = metricsHandler.unfilteredGatherer
		sampler.publish = metricsHandler.publishSnapshot
	}
	return sampler
}

func (s *dashboardSampler) run() {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		s.sample()
	}
}

func (s *dashboardSampler) sample() {
	var families []*dto.MetricFamily
	if s.gatherer != nil {
		var err error
		families, err = s.gatherer.Gather()
		if err != nil {
			return
		}
		if s.publish != nil {
			_ = s.publish(families)
		}
	} else {
		// Keep the HTTP fallback for lightweight unit-test handlers. Production
		// uses the Gatherer path and avoids metrics text encoding and reparsing.
		recorder := httptest.NewRecorder()
		s.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if recorder.Code != http.StatusOK {
			return
		}
		parsed, err := new(expfmt.TextParser).TextToMetricFamilies(recorder.Body)
		if err != nil {
			return
		}
		families = make([]*dto.MetricFamily, 0, len(parsed))
		for _, family := range parsed {
			families = append(families, family)
		}
	}
	now := time.Now()
	raw := flattenMetrics(families)
	data := deriveDashboardData(raw, s.lastRaw, now.Sub(s.lastAt).Seconds())
	point := dashboardPoint{Time: now.UnixMilli(), Data: data}
	s.mu.Lock()
	s.lastRaw, s.lastAt = raw, now
	s.points = append(s.points, point)
	cutoff := now.Add(-dashboardMemoryHistory).UnixMilli()
	first := sort.Search(len(s.points), func(i int) bool { return s.points[i].Time >= cutoff })
	if first > 0 {
		remaining := copy(s.points, s.points[first:])
		for i := remaining; i < len(s.points); i++ {
			s.points[i] = dashboardPoint{}
		}
		s.points = s.points[:remaining]
	}
	s.mu.Unlock()
	if s.storage != nil {
		s.storage.write(point)
		if now.Hour() == 3 && now.Minute() == 0 {
			s.storage.pruneBefore(now.Add(-dashboardDiskHistory))
		}
	}
}

func flattenMetrics(families []*dto.MetricFamily) map[string]float64 {
	out := make(map[string]float64)
	for _, family := range families {
		name := family.GetName()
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
	processReadRates, processRCharRates := map[string]float64{}, map[string]float64{}
	kswapdScanDelta, kswapdStealDelta := map[string]float64{}, map[string]float64{}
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
			service := labelValue(key, "service")
			setRate(data, "serviceRead."+service, counterDelta(value, previous[key]), elapsed, previous)
			data[serviceSeriesKey("serviceIOTotal", "读取MB", service)] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_io_write_bytes_total{"):
			service := labelValue(key, "service")
			setRate(data, "serviceWrite."+service, counterDelta(value, previous[key]), elapsed, previous)
			data[serviceSeriesKey("serviceIOTotal", "写入MB", service)] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_io_read_operations_total{"):
			service := labelValue(key, "service")
			setRate(data, "serviceReadIOPS."+service, counterDelta(value, previous[key]), elapsed, previous)
			data[serviceSeriesKey("serviceIOPS", "读IOPS", service)] = value / 1000
		case strings.HasPrefix(key, "node_systemd_service_io_write_operations_total{"):
			service := labelValue(key, "service")
			setRate(data, "serviceWriteIOPS."+service, counterDelta(value, previous[key]), elapsed, previous)
			data[serviceSeriesKey("serviceIOPS", "写IOPS", service)] = value / 1000
		case strings.HasPrefix(key, "node_systemd_service_cpu_psi_average{"):
			service, pressureType, period := labelValue(key, "service"), labelValue(key, "type"), labelValue(key, "period")
			data[serviceSeriesKey("serviceCPUPSI", pressureType+"."+period, service)] = value
		case strings.HasPrefix(key, "node_systemd_service_cpu_psi_seconds_total{"):
			service, pressureType := labelValue(key, "service"), labelValue(key, "type")
			label := "部分任务暂停"
			if pressureType == "full" {
				label = "所有任务暂停"
			}
			data[serviceSeriesKey("serviceCPUPSISeconds", label, service)] = value
		case strings.HasPrefix(key, "node_systemd_service_cpu_nr_switches_total{"):
			service := labelValue(key, "service")
			setRate(data, serviceSeriesKey("serviceCPUSwitch", "总切换", service), counterDelta(value, previous[key]), elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_cpu_nr_voluntary_switches_total{"):
			service := labelValue(key, "service")
			setRate(data, serviceSeriesKey("serviceCPUSwitch", "主动切换", service), counterDelta(value, previous[key]), elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_cpu_nr_involuntary_switches_total{"):
			service := labelValue(key, "service")
			setRate(data, serviceSeriesKey("serviceCPUSwitch", "被动切换", service), counterDelta(value, previous[key]), elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_process_io_rchar_bytes_total{"):
			service := labelValue(key, "service")
			processRCharRates[service] = rateValue(value, previous[key], elapsed, previous)
		case strings.HasPrefix(key, "node_systemd_service_process_io_read_bytes_total{"):
			service := labelValue(key, "service")
			rate := rateValue(value, previous[key], elapsed, previous)
			processReadRates[service] = rate
		case strings.HasPrefix(key, "node_systemd_service_memory_anon_bytes{"):
			data[serviceSeriesKey("serviceMemoryState", "匿名", labelValue(key, "service"))] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_memory_file_bytes{"):
			data[serviceSeriesKey("serviceMemoryState", "文件", labelValue(key, "service"))] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_memory_active_file_bytes{"):
			data[serviceSeriesKey("serviceMemoryState", "活跃文件", labelValue(key, "service"))] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_memory_inactive_file_bytes{"):
			data[serviceSeriesKey("serviceMemoryState", "非活跃文件", labelValue(key, "service"))] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_memory_vm_hwm_bytes{"):
			data[serviceSeriesKey("serviceMemoryState", "峰值", labelValue(key, "service"))] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_memory_swap_current_bytes{"):
			data[serviceSeriesKey("serviceMemoryState", "swap", labelValue(key, "service"))] = value / (1024 * 1024)
		case strings.HasPrefix(key, "node_systemd_service_memory_pgscan_total{"):
			data[serviceSeriesKey("serviceMemoryReclaim", "业务扫描", labelValue(key, "service"))] = value
		case strings.HasPrefix(key, "node_systemd_service_memory_pgsteal_direct_total{"):
			data[serviceSeriesKey("serviceMemoryReclaim", "业务回收", labelValue(key, "service"))] = value
		case strings.HasPrefix(key, "node_systemd_service_memory_pgscan_kswapd_total{"):
			service := labelValue(key, "service")
			data[serviceSeriesKey("serviceMemoryReclaim", "内核扫描", service)] = value
			kswapdScanDelta[service] = counterDelta(value, previous[key])
		case strings.HasPrefix(key, "node_systemd_service_memory_pgsteal_kswapd_total{"):
			service := labelValue(key, "service")
			data[serviceSeriesKey("serviceMemoryReclaim", "内核回收", service)] = value
			kswapdStealDelta[service] = counterDelta(value, previous[key])
		case strings.HasPrefix(key, "node_systemd_service_memory_pgfault_total{"):
			data[serviceSeriesKey("serviceMemoryFault", "总缺页", labelValue(key, "service"))] = value / 1000
		case strings.HasPrefix(key, "node_systemd_service_memory_pgmajfault_total{"):
			data[serviceSeriesKey("serviceMemoryFault", "IO缺页", labelValue(key, "service"))] = value / 1000
		case strings.HasPrefix(key, "node_systemd_service_memory_events_"):
			name := strings.TrimSuffix(strings.TrimPrefix(metricName(key), "node_systemd_service_memory_events_"), "_total")
			data[serviceSeriesKey("serviceMemoryEvent", name, labelValue(key, "service"))] = value
		case strings.HasPrefix(key, "node_systemd_service_memory_psi_average{"):
			service, pressureType, period := labelValue(key, "service"), labelValue(key, "type"), labelValue(key, "period")
			data[serviceSeriesKey("serviceMemoryPSI", pressureType+"."+period, service)] = value
		case strings.HasPrefix(key, "node_systemd_service_memory_psi_seconds_total{"):
			service, pressureType := labelValue(key, "service"), labelValue(key, "type")
			label := "部分任务暂停"
			if pressureType == "full" {
				label = "所有任务暂停"
			}
			data[serviceSeriesKey("serviceMemoryPSISeconds", label, service)] = value
		}
	}
	for service, readRate := range processReadRates {
		if rchar := processRCharRates[service]; rchar > 0 {
			data[serviceSeriesKey("serviceReadCache", "缓存命中比例", service)] = 1 - readRate/rchar
		}
	}
	for service, scan := range kswapdScanDelta {
		if scan > 0 {
			data[serviceSeriesKey("serviceMemoryReclaim", "内核回收比例", service)] = 100 * kswapdStealDelta[service] / scan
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

func serviceSeriesKey(prefix, metric, service string) string {
	if service == "" {
		return ""
	}
	return prefix + "." + metric + "|" + service
}

func metricName(key string) string {
	if index := strings.IndexByte(key, '{'); index >= 0 {
		return key[:index]
	}
	return key
}

func rateValue(value, old, elapsed float64, previous map[string]float64) float64 {
	if elapsed <= 0 || len(previous) == 0 {
		return 0
	}
	return counterDelta(value, old) / elapsed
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
	if seconds <= 0 || time.Duration(seconds)*time.Second > dashboardDiskHistory {
		seconds = int(dashboardDefaultHistory / time.Second)
	}
	now := time.Now()
	cutoff := now.Add(-time.Duration(seconds) * time.Second).UnixMilli()
	maxPoints := dashboardHistoryPoints
	if time.Duration(seconds)*time.Second <= dashboardMemoryHistory {
		maxPoints = dashboardShortPoints
	}
	s.mu.RLock()
	memoryPoints := make([]dashboardPoint, 0, len(s.points))
	for _, point := range s.points {
		if point.Time >= cutoff {
			memoryPoints = append(memoryPoints, point)
		}
	}
	s.mu.RUnlock()
	var diskPoints []dashboardPoint
	var diskErr error
	// Memory is authoritative for its covered interval. Read SQLite only for
	// the older gap, avoiding repeated JSON decoding of duplicate recent points.
	diskTo := now.UnixMilli()
	if len(memoryPoints) > 0 {
		diskTo = memoryPoints[0].Time - 1
	}
	diskLimit := maxPoints
	if time.Duration(seconds)*time.Second <= dashboardMemoryHistory {
		diskLimit -= len(memoryPoints)
	}
	if s.storage != nil && diskTo >= cutoff && diskLimit > 0 {
		if s.historyQueries != nil {
			select {
			case s.historyQueries <- struct{}{}:
			case <-r.Context().Done():
				http.Error(w, "history query canceled", http.StatusRequestTimeout)
				return
			}
			defer func() { <-s.historyQueries }()
		}
		diskPoints, diskErr = s.storage.readRange(r.Context(), cutoff, diskTo, diskLimit)
		if errors.Is(diskErr, context.Canceled) {
			return
		}
	}
	merged := make(map[int64]dashboardPoint, len(diskPoints)+len(memoryPoints))
	for _, point := range diskPoints {
		merged[point.Time] = point
	}
	points := make([]dashboardPoint, 0, len(memoryPoints)+len(diskPoints))
	for _, point := range memoryPoints {
		merged[point.Time] = point
	}
	for _, point := range merged {
		points = append(points, point)
	}
	sort.Slice(points, func(i, j int) bool { return points[i].Time < points[j].Time })
	if len(points) > maxPoints {
		step := float64(len(points)-1) / float64(maxPoints-1)
		reduced := make([]dashboardPoint, 0, maxPoints)
		for i := 0; i < maxPoints-1; i++ {
			reduced = append(reduced, points[int(float64(i)*step)])
		}
		reduced = append(reduced, points[len(points)-1])
		points = reduced
	}
	times := make([]int64, len(points))
	seriesKeys := make(map[string]struct{})
	for i, point := range points {
		times[i] = point.Time
		for key := range point.Data {
			seriesKeys[key] = struct{}{}
		}
	}
	series := make(map[string]dashboardSeriesValues, len(seriesKeys))
	for key := range seriesKeys {
		series[key] = dashboardSeriesValues{key: key, points: points}
	}
	response := dashboardHistoryResponse{Times: times, Series: series, From: cutoff, To: now.UnixMilli()}
	if s.storage != nil {
		status := s.storage.status()
		response.StorageEnabled = status.Enabled
		response.StorageError = status.LastError
	}
	if diskErr != nil {
		response.StorageError = diskErr.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		w.Header().Set("Content-Encoding", "gzip")
		compressed, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
		_ = json.NewEncoder(compressed).Encode(response)
		_ = compressed.Close()
		return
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
	if request.Processes == nil {
		request.Processes = s.storage.status().Processes
	}
	if request.MaxDatabaseBytes == 0 {
		request.MaxDatabaseBytes = s.storage.status().MaxDatabaseBytes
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
	if cfg.MaxDatabaseBytes < 16<<20 || cfg.MaxDatabaseBytes > 1<<40 {
		return fmt.Errorf("SQLite 最大容量必须在 16 MiB 到 1 TiB 之间")
	}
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
