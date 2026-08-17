package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type dashboardConfig struct {
	SQLiteEnabled         bool     `json:"sqlite_enabled"`
	DatabaseDir           string   `json:"database_dir"`
	PrometheusRegisterURL string   `json:"prometheus_register_url"`
	BusinessServices      []string `json:"business_services"`
	Processes             []string `json:"processes"`
}

type dashboardStorageStatus struct {
	Enabled               bool     `json:"enabled"`
	Directory             string   `json:"directory"`
	Database              string   `json:"database"`
	SizeBytes             int64    `json:"size_bytes"`
	LastError             string   `json:"last_error,omitempty"`
	PrometheusRegisterURL string   `json:"prometheus_register_url"`
	BusinessServices      []string `json:"business_services"`
	Processes             []string `json:"processes"`
}

type dashboardStorage struct {
	mu                    sync.RWMutex
	configPath            string
	dir                   string
	dbPath                string
	enabled               bool
	db                    *sql.DB
	lastError             string
	prometheusRegisterURL string
	businessServices      []string
	processes             []string
}

func newDashboardStorage() (*dashboardStorage, error) {
	dataRoot := nodeExporterDataRoot()
	s := &dashboardStorage{
		configPath: filepath.Join(dataRoot, "config.json"),
		dir:        filepath.Join(dataRoot, "db"),
	}
	s.dbPath = filepath.Join(s.dir, "history.db")
	cfg, err := s.loadConfig()
	if err != nil {
		return nil, err
	}
	s.enabled = cfg.SQLiteEnabled
	s.prometheusRegisterURL = cfg.PrometheusRegisterURL
	s.businessServices = append([]string(nil), cfg.BusinessServices...)
	s.processes = append([]string(nil), cfg.Processes...)
	if s.enabled || fileExists(s.dbPath) {
		if err := s.open(); err != nil {
			s.lastError = err.Error()
		}
	}
	return s, nil
}

func nodeExporterDataRoot() string {
	executable, err := os.Executable()
	if err != nil {
		return "/var/lib/node_exporter"
	}
	appRoot := filepath.Dir(executable)
	if filepath.Base(appRoot) == "sbin" {
		appRoot = filepath.Dir(appRoot)
	}
	appStore := filepath.Dir(appRoot)
	if filepath.Base(appStore) == "@appstore" {
		return filepath.Join(filepath.Dir(appStore), "@appstore", "com.ugreen.node_exporter")
	}
	return "/var/lib/node_exporter"
}

func (s *dashboardStorage) loadConfig() (dashboardConfig, error) {
	cfg := dashboardConfig{DatabaseDir: s.dir}
	data, err := os.ReadFile(s.configPath)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, fmt.Errorf("read dashboard config: %w", err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("decode dashboard config: %w", err)
	}
	return cfg, nil
}

func (s *dashboardStorage) saveConfigLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.configPath), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(dashboardConfig{SQLiteEnabled: s.enabled, DatabaseDir: s.dir, PrometheusRegisterURL: s.prometheusRegisterURL, BusinessServices: s.businessServices, Processes: s.processes}, "", "  ")
	if err != nil {
		return err
	}
	temporary := s.configPath + ".tmp"
	if err := os.WriteFile(temporary, data, 0644); err != nil {
		return err
	}
	return os.Rename(temporary, s.configPath)
}

func (s *dashboardStorage) open() error {
	if s.db != nil {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0755); err != nil {
		return err
	}
	db, err := sql.Open("sqlite3", s.dbPath+"?_busy_timeout=5000&_journal_mode=WAL&_synchronous=NORMAL")
	if err != nil {
		return err
	}
	if _, err = db.Exec(`CREATE TABLE IF NOT EXISTS dashboard_point (
		ts INTEGER PRIMARY KEY NOT NULL,
		data TEXT NOT NULL
	); CREATE INDEX IF NOT EXISTS idx_dashboard_point_ts ON dashboard_point(ts);`); err != nil {
		db.Close()
		return err
	}
	s.db = db
	return nil
}

func (s *dashboardStorage) setEnabled(enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = enabled
	if enabled {
		if err := s.open(); err != nil {
			s.lastError = err.Error()
			return err
		}
	}
	if err := s.saveConfigLocked(); err != nil {
		s.lastError = err.Error()
		return err
	}
	s.lastError = ""
	return nil
}

func (s *dashboardStorage) updateConfig(cfg dashboardConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.enabled = cfg.SQLiteEnabled
	s.prometheusRegisterURL = cfg.PrometheusRegisterURL
	s.businessServices = append([]string(nil), cfg.BusinessServices...)
	s.processes = append([]string(nil), cfg.Processes...)
	if s.enabled {
		if err := s.open(); err != nil {
			s.lastError = err.Error()
			return err
		}
	}
	if err := s.saveConfigLocked(); err != nil {
		s.lastError = err.Error()
		return err
	}
	s.lastError = ""
	return nil
}

func (s *dashboardStorage) write(point dashboardPoint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.enabled {
		return
	}
	if err := s.open(); err != nil {
		s.lastError = err.Error()
		return
	}
	data, err := json.Marshal(point.Data)
	if err == nil {
		_, err = s.db.Exec(`INSERT OR REPLACE INTO dashboard_point(ts,data) VALUES(?,?)`, point.Time, string(data))
	}
	if err != nil {
		s.lastError = err.Error()
	} else {
		s.lastError = ""
	}
}

func (s *dashboardStorage) readSince(cutoff int64) ([]dashboardPoint, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.db == nil {
		return nil, nil
	}
	rows, err := s.db.Query(`SELECT ts,data FROM dashboard_point WHERE ts >= ? ORDER BY ts`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []dashboardPoint
	for rows.Next() {
		var point dashboardPoint
		var data string
		if err := rows.Scan(&point.Time, &data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(data), &point.Data); err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	return points, rows.Err()
}

func (s *dashboardStorage) status() dashboardStorageStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	status := dashboardStorageStatus{Enabled: s.enabled, Directory: s.dir, Database: s.dbPath, LastError: s.lastError, PrometheusRegisterURL: s.prometheusRegisterURL, BusinessServices: append([]string(nil), s.businessServices...), Processes: append([]string(nil), s.processes...)}
	if info, err := os.Stat(s.dbPath); err == nil {
		status.SizeBytes = info.Size()
	}
	return status
}

func (s *dashboardStorage) pruneBefore(cutoff time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db != nil {
		_, _ = s.db.Exec(`DELETE FROM dashboard_point WHERE ts < ?`, cutoff.UnixMilli())
	}
}

func fileExists(path string) bool { _, err := os.Stat(path); return err == nil }
