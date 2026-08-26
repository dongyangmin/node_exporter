package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type testDashboardHistoryResponse struct {
	Times  []int64               `json:"times"`
	Series map[string][]*float64 `json:"series"`
	From   int64                 `json:"from"`
	To     int64                 `json:"to"`
}

func TestDashboardSamplerDerivesMetrics(t *testing.T) {
	metrics := `# TYPE node_cpu_seconds_total counter
node_cpu_seconds_total{cpu="0",mode="idle"} 100
node_cpu_seconds_total{cpu="0",mode="user"} 100
# TYPE node_memory_MemTotal_bytes gauge
node_memory_MemTotal_bytes 1000
# TYPE node_memory_MemAvailable_bytes gauge
node_memory_MemAvailable_bytes 250
# TYPE node_load1 gauge
node_load1 1.5
`
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(metrics)) })
	s := newDashboardSampler(h)
	s.lastRaw = map[string]float64{
		"node_cpu_seconds_total{cpu=0,mode=idle}": 90,
		"node_cpu_seconds_total{cpu=0,mode=user}": 80,
	}
	s.lastAt = time.Now().Add(-10 * time.Second)
	s.sample()
	if len(s.points) != 1 {
		t.Fatalf("got %d points", len(s.points))
	}
	got := s.points[0].Data
	if got["cpu"] < 66 || got["cpu"] > 67 {
		t.Fatalf("cpu = %v", got["cpu"])
	}
	if got["memory"] != 75 {
		t.Fatalf("memory = %v", got["memory"])
	}
	if got["load1"] != 1.5 {
		t.Fatalf("load1 = %v", got["load1"])
	}
}

func TestDashboardHistoryEndpoint(t *testing.T) {
	s := &dashboardSampler{points: []dashboardPoint{{Time: time.Now().UnixMilli(), Data: map[string]float64{"cpu": 12}}}}
	r := httptest.NewRequest(http.MethodGet, "/api/dashboard/history?seconds=900", nil)
	w := httptest.NewRecorder()
	s.serveHistory(w, r)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"cpu":[12]`) {
		t.Fatalf("response code=%d body=%s", w.Code, w.Body.String())
	}
}

func TestDashboardHistorySupportsGzip(t *testing.T) {
	s := &dashboardSampler{points: []dashboardPoint{{Time: time.Now().UnixMilli(), Data: map[string]float64{"cpu": 12}}}}
	r := httptest.NewRequest(http.MethodGet, "/api/dashboard/history?seconds=900", nil)
	r.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	s.serveHistory(w, r)
	if w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("content encoding = %q", w.Header().Get("Content-Encoding"))
	}
	reader, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var response testDashboardHistoryResponse
	if err := json.NewDecoder(reader).Decode(&response); err != nil {
		t.Fatal(err)
	}
	if len(response.Times) != 1 || response.Series["cpu"][0] == nil || *response.Series["cpu"][0] != 12 {
		t.Fatalf("response = %#v", response)
	}
}

func TestDashboardHistoryDefaultsToFifteenMinutes(t *testing.T) {
	now := time.Now()
	s := &dashboardSampler{points: []dashboardPoint{
		{Time: now.Add(-20 * time.Minute).UnixMilli(), Data: map[string]float64{"cpu": 1}},
		{Time: now.Add(-10 * time.Minute).UnixMilli(), Data: map[string]float64{"cpu": 2}},
	}}
	r := httptest.NewRequest(http.MethodGet, "/api/dashboard/history", nil)
	w := httptest.NewRecorder()
	s.serveHistory(w, r)
	var response testDashboardHistoryResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Times) != 1 || response.Series["cpu"][0] == nil || *response.Series["cpu"][0] != 2 {
		t.Fatalf("expected only the last 15 minutes, got %#v", response)
	}
	if response.To-response.From < int64(14*time.Minute/time.Millisecond) || response.To-response.From > int64(16*time.Minute/time.Millisecond) {
		t.Fatalf("unexpected default chart range: from=%d to=%d", response.From, response.To)
	}
}

func TestDashboardFifteenMinuteHistoryReturnsUpToOneHundredEightyPoints(t *testing.T) {
	now := time.Now()
	points := make([]dashboardPoint, 0, dashboardShortPoints+20)
	for i := 0; i < dashboardShortPoints+20; i++ {
		points = append(points, dashboardPoint{
			Time: now.Add(-time.Duration(dashboardShortPoints+20-i) * 4 * time.Second).UnixMilli(),
			Data: map[string]float64{"cpu": float64(i)},
		})
	}
	s := &dashboardSampler{points: points}
	r := httptest.NewRequest(http.MethodGet, "/api/dashboard/history?seconds=900", nil)
	w := httptest.NewRecorder()
	s.serveHistory(w, r)
	var response testDashboardHistoryResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if len(response.Times) != dashboardShortPoints {
		t.Fatalf("got %d points, want %d", len(response.Times), dashboardShortPoints)
	}
}

func TestDeriveDashboardResourceSeries(t *testing.T) {
	old := map[string]float64{
		"node_disk_read_bytes_total{device=sda}":                          100,
		"node_disk_reads_completed_total{device=sda}":                     10,
		"node_systemd_service_cpu_seconds_total{service=smbd.service}":    20,
		"node_systemd_service_io_write_bytes_total{service=smbd.service}": 1000,
	}
	raw := map[string]float64{
		"node_disk_read_bytes_total{device=sda}":                          1124,
		"node_disk_reads_completed_total{device=sda}":                     20,
		"node_systemd_service_cpu_seconds_total{service=smbd.service}":    25,
		"node_systemd_service_memory_current_bytes{service=smbd.service}": 4096,
		"node_systemd_service_io_write_bytes_total{service=smbd.service}": 2024,
	}
	got := deriveDashboardData(raw, old, 10)
	for key, want := range map[string]float64{
		"diskRead.sda":               102.4,
		"diskReadIOPS.sda":           1,
		"serviceCPU.smbd.service":    0.5,
		"serviceMemory.smbd.service": 4096,
		"serviceWrite.smbd.service":  102.4,
	} {
		if math.Abs(got[key]-want) > 0.001 {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
}

func TestDashboardStoragePersistsPoints(t *testing.T) {
	dir := t.TempDir()
	s := &dashboardStorage{configPath: filepath.Join(dir, "config.json"), dir: filepath.Join(dir, "db")}
	s.dbPath = filepath.Join(s.dir, "history.db")
	if err := s.setEnabled(true); err != nil {
		t.Fatal(err)
	}
	point := dashboardPoint{Time: time.Now().UnixMilli(), Data: map[string]float64{"cpu": 42}}
	s.write(point)
	points, err := s.readRange(context.Background(), point.Time-1, point.Time+1, dashboardHistoryPoints)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) != 1 || points[0].Data["cpu"] != 42 {
		t.Fatalf("points = %#v", points)
	}
	data, err := os.ReadFile(s.configPath)
	if err != nil || !strings.Contains(string(data), `"sqlite_enabled": true`) {
		t.Fatalf("config=%s err=%v", data, err)
	}
}

func TestDashboardStorageUsesSeparateReadWritePools(t *testing.T) {
	dir := t.TempDir()
	s := &dashboardStorage{configPath: filepath.Join(dir, "config.json"), dir: filepath.Join(dir, "db")}
	s.dbPath = filepath.Join(s.dir, "history.db")
	if err := s.setEnabled(true); err != nil {
		t.Fatal(err)
	}
	if got := s.writeDB.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("write pool max connections = %d, want 1", got)
	}
	if got := s.readDB.Stats().MaxOpenConnections; got != 3 {
		t.Fatalf("read pool max connections = %d, want 3", got)
	}
}

func TestDashboardStorageDefaultsToEnabled(t *testing.T) {
	dir := t.TempDir()
	s := &dashboardStorage{configPath: filepath.Join(dir, "config.json"), dir: filepath.Join(dir, "db")}
	cfg, err := s.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.SQLiteEnabled {
		t.Fatal("SQLite history must be enabled by default for new installations")
	}
	if cfg.MaxDatabaseBytes != 2<<30 {
		t.Fatalf("default database limit = %d, want %d", cfg.MaxDatabaseBytes, int64(2<<30))
	}
}

func TestDashboardStorageDownsamplesAcrossFullRange(t *testing.T) {
	dir := t.TempDir()
	s := &dashboardStorage{configPath: filepath.Join(dir, "config.json"), dir: filepath.Join(dir, "db")}
	s.dbPath = filepath.Join(s.dir, "history.db")
	if err := s.setEnabled(true); err != nil {
		t.Fatal(err)
	}
	const total = dashboardHistoryPoints*2 + 5
	const interval = int64(5000)
	for i := 0; i < total; i++ {
		s.write(dashboardPoint{Time: int64(i+1) * interval, Data: map[string]float64{"value": float64(i + 1)}})
	}
	points, err := s.readRange(context.Background(), interval, total*interval, dashboardHistoryPoints)
	if err != nil {
		t.Fatal(err)
	}
	if len(points) > dashboardHistoryPoints || len(points) < dashboardHistoryPoints-2 {
		t.Fatalf("got %d downsampled points, want approximately %d", len(points), dashboardHistoryPoints)
	}
	if points[0].Time > 3*interval || points[len(points)-1].Time != total*interval {
		t.Fatalf("expected points spanning the full range, first=%d last=%d", points[0].Time, points[len(points)-1].Time)
	}
}

func TestDashboardStorageReadRangeHonorsCancellation(t *testing.T) {
	dir := t.TempDir()
	s := &dashboardStorage{configPath: filepath.Join(dir, "config.json"), dir: filepath.Join(dir, "db")}
	s.dbPath = filepath.Join(s.dir, "history.db")
	if err := s.setEnabled(true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := s.readRange(ctx, 0, time.Now().UnixMilli(), dashboardHistoryPoints)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
}

func TestDashboardStorageDeletesOldestRowsAboveSizeLimit(t *testing.T) {
	dir := t.TempDir()
	s := &dashboardStorage{configPath: filepath.Join(dir, "config.json"), dir: filepath.Join(dir, "db"), enabled: true, maxDatabaseBytes: 256 << 10}
	s.dbPath = filepath.Join(s.dir, "history.db")
	if err := s.open(); err != nil {
		t.Fatal(err)
	}
	tx, err := s.writeDB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("x", 2048)
	for i := 1; i <= 400; i++ {
		if _, err := tx.Exec(`INSERT INTO dashboard_point(ts,data) VALUES(?,?)`, i, payload); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := s.enforceSizeLimitLocked(); err != nil {
		t.Fatal(err)
	}
	if size := databaseFilesSize(s.dbPath); size > s.maxDatabaseBytes {
		t.Fatalf("database size %d exceeds limit %d", size, s.maxDatabaseBytes)
	}
	var count, oldest int
	if err := s.writeDB.QueryRow(`SELECT COUNT(*), COALESCE(MIN(ts),0) FROM dashboard_point`).Scan(&count, &oldest); err != nil {
		t.Fatal(err)
	}
	if count >= 400 || oldest <= 1 {
		t.Fatalf("oldest records were not removed: count=%d oldest=%d", count, oldest)
	}
}

func TestValidateDashboardConfig(t *testing.T) {
	cfg := dashboardConfig{MaxDatabaseBytes: 2 << 30, PrometheusRegisterURL: "http://prometheus.local/register", BusinessServices: []string{"smbd", "nginx.service"}, Processes: []string{"smbd", "nginx"}}
	if err := validateDashboardConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.BusinessServices[0] != "smbd.service" {
		t.Fatalf("business=%v", cfg.BusinessServices)
	}
	cfg.Processes = make([]string, 11)
	if err := validateDashboardConfig(&cfg); err == nil {
		t.Fatal("expected process limit error")
	}
	cfg.Processes = nil
	cfg.MaxDatabaseBytes = 15 << 20
	if err := validateDashboardConfig(&cfg); err == nil {
		t.Fatal("expected database size limit error")
	}
}

func TestDeriveExtendedServiceDashboardSeries(t *testing.T) {
	old := map[string]float64{
		"node_systemd_service_cpu_nr_switches_total{service=smbd.service}":        100,
		"node_systemd_service_process_io_rchar_bytes_total{service=smbd.service}": 1000,
		"node_systemd_service_process_io_read_bytes_total{service=smbd.service}":  200,
		"node_systemd_service_memory_pgscan_kswapd_total{service=smbd.service}":   10,
		"node_systemd_service_memory_pgsteal_kswapd_total{service=smbd.service}":  5,
	}
	raw := map[string]float64{
		"node_systemd_service_cpu_nr_switches_total{service=smbd.service}":                     120,
		"node_systemd_service_cpu_psi_average{period=avg60,service=smbd.service,type=some}":    1.5,
		"node_systemd_service_cpu_psi_seconds_total{service=smbd.service,type=some}":           12.5,
		"node_systemd_service_cpu_psi_seconds_total{service=smbd.service,type=full}":           3.25,
		"node_systemd_service_process_io_rchar_bytes_total{service=smbd.service}":              2000,
		"node_systemd_service_process_io_read_bytes_total{service=smbd.service}":               400,
		"node_systemd_service_memory_anon_bytes{service=smbd.service}":                         2 * 1024 * 1024,
		"node_systemd_service_memory_pgscan_kswapd_total{service=smbd.service}":                20,
		"node_systemd_service_memory_pgsteal_kswapd_total{service=smbd.service}":               13,
		"node_systemd_service_memory_events_oom_total{service=smbd.service}":                   2,
		"node_systemd_service_io_read_operations_total{service=smbd.service}":                  3000,
		"node_systemd_service_io_write_operations_total{service=smbd.service}":                 1500,
		"node_systemd_service_memory_psi_average{period=avg60,service=smbd.service,type=some}": 0.75,
		"node_systemd_service_memory_psi_seconds_total{service=smbd.service,type=some}":        8.5,
		"node_systemd_service_memory_psi_seconds_total{service=smbd.service,type=full}":        1.25,
	}
	got := deriveDashboardData(raw, old, 10)
	checks := map[string]float64{
		"serviceCPUSwitch.总切换|smbd.service":           2,
		"serviceCPUPSI.some.avg60|smbd.service":       1.5,
		"serviceCPUPSISeconds.部分任务暂停|smbd.service":    12.5,
		"serviceCPUPSISeconds.所有任务暂停|smbd.service":    3.25,
		"serviceReadCache.缓存命中比例|smbd.service":        0.8,
		"serviceMemoryState.匿名|smbd.service":          2,
		"serviceMemoryReclaim.内核回收比例|smbd.service":    80,
		"serviceMemoryEvent.oom|smbd.service":         2,
		"serviceMemoryPSI.some.avg60|smbd.service":    0.75,
		"serviceMemoryPSISeconds.部分任务暂停|smbd.service": 8.5,
		"serviceMemoryPSISeconds.所有任务暂停|smbd.service": 1.25,
		"serviceIOPS.读IOPS|smbd.service":              3,
		"serviceIOPS.写IOPS|smbd.service":              1.5,
	}
	for key, want := range checks {
		if math.Abs(got[key]-want) > 0.001 {
			t.Errorf("%s=%v want %v", key, got[key], want)
		}
	}
}
