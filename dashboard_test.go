package main

import (
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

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
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"cpu":12`) {
		t.Fatalf("response code=%d body=%s", w.Code, w.Body.String())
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
	points, err := s.readSince(point.Time - 1)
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

func TestValidateDashboardConfig(t *testing.T) {
	cfg := dashboardConfig{PrometheusRegisterURL: "http://prometheus.local/register", BusinessServices: []string{"smbd", "nginx.service"}, Processes: []string{"smbd", "nginx"}}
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
}
