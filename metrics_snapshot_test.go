package main

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-kit/log"
	"github.com/prometheus/client_golang/prometheus"
)

func newMetricsSnapshotTestHandler() *handler {
	return &handler{
		logger:                log.NewNopLogger(),
		snapshotHits:          prometheus.NewCounter(prometheus.CounterOpts{Name: "test_snapshot_hits_total", Help: "test"}),
		snapshotMisses:        prometheus.NewCounter(prometheus.CounterOpts{Name: "test_snapshot_misses_total", Help: "test"}),
		snapshotBuildDuration: prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_snapshot_duration_seconds", Help: "test"}),
		snapshotPlainBytes:    prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_snapshot_plain_bytes", Help: "test"}),
		snapshotGzipBytes:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_snapshot_gzip_bytes", Help: "test"}),
		snapshotGenerated:     prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_snapshot_generated_seconds", Help: "test"}),
		snapshotFailures:      prometheus.NewCounter(prometheus.CounterOpts{Name: "test_snapshot_failures_total", Help: "test"}),
	}
}

func TestMetricsSnapshotServesPlainAndGzip(t *testing.T) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{Name: "snapshot_test_value", Help: "test value"}, func() float64 { return 42 }))
	families, err := registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	h := newMetricsSnapshotTestHandler()
	if err := h.publishSnapshot(families); err != nil {
		t.Fatal(err)
	}

	plainRequest := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	plainResponse := httptest.NewRecorder()
	h.ServeHTTP(plainResponse, plainRequest)
	if plainResponse.Code != http.StatusOK || !strings.Contains(plainResponse.Body.String(), "snapshot_test_value 42") {
		t.Fatalf("plain response code=%d body=%s", plainResponse.Code, plainResponse.Body.String())
	}

	gzipRequest := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	gzipRequest.Header.Set("Accept-Encoding", "gzip")
	gzipResponse := httptest.NewRecorder()
	h.ServeHTTP(gzipResponse, gzipRequest)
	if gzipResponse.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("content encoding = %q", gzipResponse.Header().Get("Content-Encoding"))
	}
	reader, err := gzip.NewReader(gzipResponse.Body)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if string(decoded) != plainResponse.Body.String() {
		t.Fatal("plain and gzip responses contain different snapshots")
	}
}

func TestAcceptsGzipHonorsDisabledEncoding(t *testing.T) {
	if !acceptsGzip("br, gzip, deflate") {
		t.Fatal("gzip should be accepted")
	}
	if acceptsGzip("gzip;q=0, br") {
		t.Fatal("gzip;q=0 must not be accepted")
	}
}
