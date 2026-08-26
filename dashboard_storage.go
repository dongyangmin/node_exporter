package main

import (
	"context"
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
	MaxDatabaseBytes      int64    `json:"max_database_bytes"`
	PrometheusRegisterURL string   `json:"prometheus_register_url"`
	BusinessServices      []string `json:"business_services"`
	Processes             []string `json:"processes"`
}

type dashboardStorageStatus struct {
	Enabled               bool     `json:"enabled"`
	Directory             string   `json:"directory"`
	Database              string   `json:"database"`
	SizeBytes             int64    `json:"size_bytes"`
	MaxDatabaseBytes      int64    `json:"max_database_bytes"`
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
	maxDatabaseBytes      int64
	writeDB               *sql.DB
	readDB                *sql.DB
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
	s.maxDatabaseBytes = cfg.MaxDatabaseBytes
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
	// Dashboard history depends on SQLite once the bounded in-memory window has
	// elapsed. Enable it by default for new installations; an existing config
	// with sqlite_enabled=false remains an explicit user choice.
	cfg := dashboardConfig{SQLiteEnabled: true, DatabaseDir: s.dir, MaxDatabaseBytes: 2 << 30}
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
	data, err := json.MarshalIndent(dashboardConfig{SQLiteEnabled: s.enabled, DatabaseDir: s.dir, MaxDatabaseBytes: s.maxDatabaseBytes, PrometheusRegisterURL: s.prometheusRegisterURL, BusinessServices: s.businessServices, Processes: s.processes}, "", "  ")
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
	if s.writeDB != nil && s.readDB != nil {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0755); err != nil {
		return err
	}
	writeDB, err := sql.Open("sqlite3", s.dbPath+"?_busy_timeout=5000&_journal_mode=WAL&_synchronous=NORMAL")
	if err != nil {
		return err
	}
	writeDB.SetMaxOpenConns(1)
	writeDB.SetMaxIdleConns(1)
	if _, err = writeDB.Exec(`PRAGMA cache_size=-512; PRAGMA temp_store=FILE; PRAGMA mmap_size=0;`); err != nil {
		writeDB.Close()
		return err
	}
	if _, err = writeDB.Exec(`CREATE TABLE IF NOT EXISTS dashboard_point (
		ts INTEGER PRIMARY KEY NOT NULL,
		data TEXT NOT NULL
	); CREATE INDEX IF NOT EXISTS idx_dashboard_point_ts ON dashboard_point(ts);`); err != nil {
		writeDB.Close()
		return err
	}
	readDB, err := sql.Open("sqlite3", "file:"+s.dbPath+"?mode=ro&_busy_timeout=5000&_query_only=1")
	if err != nil {
		writeDB.Close()
		return err
	}
	readDB.SetMaxOpenConns(3)
	readDB.SetMaxIdleConns(3)
	if err := readDB.Ping(); err != nil {
		readDB.Close()
		writeDB.Close()
		return err
	}
	s.writeDB = writeDB
	s.readDB = readDB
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
	s.maxDatabaseBytes = cfg.MaxDatabaseBytes
	s.prometheusRegisterURL = cfg.PrometheusRegisterURL
	s.businessServices = append([]string(nil), cfg.BusinessServices...)
	s.processes = append([]string(nil), cfg.Processes...)
	if s.enabled {
		if err := s.open(); err != nil {
			s.lastError = err.Error()
			return err
		}
		if err := s.enforceSizeLimitLocked(); err != nil {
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
		_, err = s.writeDB.Exec(`INSERT OR REPLACE INTO dashboard_point(ts,data) VALUES(?,?)`, point.Time, string(data))
	}
	if err != nil {
		s.lastError = err.Error()
	} else {
		err = s.enforceSizeLimitLocked()
		if err != nil {
			s.lastError = err.Error()
		} else {
			s.lastError = ""
		}
	}
}

func (s *dashboardStorage) enforceSizeLimitLocked() error {
	limit := s.maxDatabaseBytes
	if s.writeDB == nil || limit <= 0 {
		return nil
	}
	for attempt := 0; attempt < 5; attempt++ {
		size := databaseFilesSize(s.dbPath)
		if size <= limit {
			return nil
		}
		var count int64
		if err := s.writeDB.QueryRow(`SELECT COUNT(*) FROM dashboard_point`).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			break
		}
		// Delete enough oldest rows to bring the compacted database down to about
		// 70% of the configured cap, leaving 30% headroom before the next cleanup.
		targetSize := limit * 70 / 100
		deleteCount := count*(size-targetSize)/size + 1
		if deleteCount > count {
			deleteCount = count
		}
		if _, err := s.writeDB.Exec(`DELETE FROM dashboard_point WHERE ts IN (SELECT ts FROM dashboard_point ORDER BY ts LIMIT ?)`, deleteCount); err != nil {
			return err
		}
		_, _ = s.writeDB.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
		if _, err := s.writeDB.Exec(`VACUUM`); err != nil {
			return err
		}
		_, _ = s.writeDB.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	size := databaseFilesSize(s.dbPath)
	if size > limit {
		return fmt.Errorf("SQLite 数据库大小 %d 仍超过限制 %d", size, limit)
	}
	return nil
}

func databaseFilesSize(path string) int64 {
	var size int64
	for _, candidate := range []string{path, path + "-wal", path + "-shm"} {
		if info, err := os.Stat(candidate); err == nil {
			size += info.Size()
		}
	}
	return size
}

func (s *dashboardStorage) readRange(ctx context.Context, from, to int64, maxPoints int) ([]dashboardPoint, error) {
	s.mu.RLock()
	readDB := s.readDB
	s.mu.RUnlock()
	if readDB == nil || maxPoints <= 0 || to < from {
		return nil, nil
	}
	// Generate at most maxPoints buckets and perform one primary-key range seek
	// per bucket. Avoid GROUP BY over the full history range: repeated dashboard
	// refreshes must not build large SQLite temporary aggregation structures.
	span := to - from + 1
	step := (span + int64(maxPoints) - 1) / int64(maxPoints)
	if step < 1 {
		step = 1
	}
	rows, err := readDB.QueryContext(ctx, `
		WITH RECURSIVE bucket(number) AS (
			SELECT 0
			UNION ALL
			SELECT number + 1 FROM bucket WHERE number + 1 < ?
		), selected_ts AS (
			SELECT (
				SELECT ts FROM dashboard_point
				WHERE ts BETWEEN (? + bucket.number * ?)
					AND MIN(? + (bucket.number + 1) * ? - 1, ?)
				ORDER BY ts DESC
				LIMIT 1
			) AS ts
			FROM bucket
		)
		SELECT point.ts, point.data
		FROM selected_ts
		JOIN dashboard_point AS point ON point.ts = selected_ts.ts
		ORDER BY point.ts`, maxPoints, from, step, from, step, to)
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
	status := dashboardStorageStatus{Enabled: s.enabled, Directory: s.dir, Database: s.dbPath, SizeBytes: databaseFilesSize(s.dbPath), MaxDatabaseBytes: s.maxDatabaseBytes, LastError: s.lastError, PrometheusRegisterURL: s.prometheusRegisterURL, BusinessServices: append([]string(nil), s.businessServices...), Processes: append([]string(nil), s.processes...)}
	return status
}

func (s *dashboardStorage) pruneBefore(cutoff time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writeDB != nil {
		_, _ = s.writeDB.Exec(`DELETE FROM dashboard_point WHERE ts < ?`, cutoff.UnixMilli())
	}
}

func fileExists(path string) bool { _, err := os.Stat(path); return err == nil }
