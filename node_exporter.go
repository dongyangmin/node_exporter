// Copyright 2015 The Prometheus Authors
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	stdlog "log"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"os/user"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/promlog"
	"github.com/prometheus/common/promlog/flag"

	"github.com/alecthomas/kingpin/v2"
	"github.com/go-kit/log"
	"github.com/go-kit/log/level"
	"github.com/prometheus/client_golang/prometheus"
	promcollectors "github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/version"
	"github.com/prometheus/exporter-toolkit/web"
	"github.com/prometheus/exporter-toolkit/web/kingpinflag"
	"github.com/prometheus/node_exporter/collector"
)

// handler wraps an unfiltered http.Handler but uses a filtered handler,
// created on the fly, if filtering is requested. Create instances with
// newHandler.
type handler struct {
	unfilteredHandler http.Handler
	// exporterMetricsRegistry is a separate registry for the metrics about
	// the exporter itself.
	exporterMetricsRegistry *prometheus.Registry
	unfilteredGatherer      prometheus.Gatherer
	includeExporterMetrics  bool
	maxRequests             int
	logger                  log.Logger
	snapshot                atomic.Pointer[metricsSnapshot]
	snapshotHits            prometheus.Counter
	snapshotMisses          prometheus.Counter
	snapshotBuildDuration   prometheus.Gauge
	snapshotPlainBytes      prometheus.Gauge
	snapshotGzipBytes       prometheus.Gauge
	snapshotGenerated       prometheus.Gauge
	snapshotFailures        prometheus.Counter
}

type metricsSnapshot struct {
	generatedAt time.Time
	plain       []byte
	gzip        []byte
}

func newHandler(includeExporterMetrics bool, maxRequests int, logger log.Logger) *handler {
	h := &handler{
		exporterMetricsRegistry: prometheus.NewRegistry(),
		includeExporterMetrics:  includeExporterMetrics,
		maxRequests:             maxRequests,
		logger:                  logger,
		snapshotHits:            prometheus.NewCounter(prometheus.CounterOpts{Name: "node_exporter_snapshot_cache_hits_total", Help: "Number of unfiltered metrics requests served from the shared snapshot."}),
		snapshotMisses:          prometheus.NewCounter(prometheus.CounterOpts{Name: "node_exporter_snapshot_cache_misses_total", Help: "Number of unfiltered metrics requests that could not use a snapshot."}),
		snapshotBuildDuration:   prometheus.NewGauge(prometheus.GaugeOpts{Name: "node_exporter_snapshot_build_duration_seconds", Help: "Time spent encoding the latest shared metrics snapshot."}),
		snapshotPlainBytes:      prometheus.NewGauge(prometheus.GaugeOpts{Name: "node_exporter_snapshot_plain_bytes", Help: "Size of the uncompressed shared metrics snapshot."}),
		snapshotGzipBytes:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "node_exporter_snapshot_gzip_bytes", Help: "Size of the gzip-compressed shared metrics snapshot."}),
		snapshotGenerated:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "node_exporter_snapshot_generated_timestamp_seconds", Help: "Unix timestamp when the latest shared metrics snapshot was generated."}),
		snapshotFailures:        prometheus.NewCounter(prometheus.CounterOpts{Name: "node_exporter_snapshot_build_failures_total", Help: "Number of failures while building a shared metrics snapshot."}),
	}
	h.exporterMetricsRegistry.MustRegister(h.snapshotHits, h.snapshotMisses, h.snapshotBuildDuration, h.snapshotPlainBytes, h.snapshotGzipBytes, h.snapshotGenerated, h.snapshotFailures)
	if h.includeExporterMetrics {
		h.exporterMetricsRegistry.MustRegister(
			promcollectors.NewProcessCollector(promcollectors.ProcessCollectorOpts{}),
			promcollectors.NewGoCollector(),
		)
	}
	if innerHandler, err := h.innerHandler(); err != nil {
		panic(fmt.Sprintf("Couldn't create metrics handler: %s", err))
	} else {
		h.unfilteredHandler = innerHandler
	}
	return h
}

// ServeHTTP implements http.Handler.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	filters := r.URL.Query()["collect[]"]
	level.Debug(h.logger).Log("msg", "collect query:", "filters", filters)

	if len(filters) == 0 {
		if snapshot := h.snapshot.Load(); snapshot != nil {
			h.snapshotHits.Inc()
			h.serveSnapshot(w, r, snapshot)
			return
		}
		h.snapshotMisses.Inc()
		// The synchronous startup sample normally publishes the snapshot before
		// HTTP starts. Keep a live fallback for startup failures and tests.
		h.unfilteredHandler.ServeHTTP(w, r)
		return
	}
	// To serve filtered metrics, we create a filtering handler on the fly.
	filteredHandler, err := h.innerHandler(filters...)
	if err != nil {
		level.Warn(h.logger).Log("msg", "Couldn't create filtered metrics handler:", "err", err)
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(fmt.Sprintf("Couldn't create filtered metrics handler: %s", err)))
		return
	}
	filteredHandler.ServeHTTP(w, r)
}

func (h *handler) serveSnapshot(w http.ResponseWriter, r *http.Request, snapshot *metricsSnapshot) {
	w.Header().Set("Content-Type", string(expfmt.FmtText))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept-Encoding")
	w.Header().Set("X-Node-Exporter-Snapshot-Age", time.Since(snapshot.generatedAt).Round(time.Millisecond).String())
	data := snapshot.plain
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		data = snapshot.gzip
	}
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	_, _ = w.Write(data)
}

func acceptsGzip(value string) bool {
	for _, encoding := range strings.Split(value, ",") {
		parts := strings.Split(strings.TrimSpace(encoding), ";")
		if len(parts) == 0 || strings.TrimSpace(parts[0]) != "gzip" {
			continue
		}
		for _, parameter := range parts[1:] {
			if strings.TrimSpace(parameter) == "q=0" {
				return false
			}
		}
		return true
	}
	return false
}

func (h *handler) publishSnapshot(families []*dto.MetricFamily) error {
	started := time.Now()
	var plain bytes.Buffer
	encoder := expfmt.NewEncoder(&plain, expfmt.FmtText)
	for _, family := range families {
		if err := encoder.Encode(family); err != nil {
			h.snapshotFailures.Inc()
			return err
		}
	}
	var compressed bytes.Buffer
	gzipWriter, err := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
	if err != nil {
		h.snapshotFailures.Inc()
		return err
	}
	if _, err = gzipWriter.Write(plain.Bytes()); err != nil {
		_ = gzipWriter.Close()
		h.snapshotFailures.Inc()
		return err
	}
	if err = gzipWriter.Close(); err != nil {
		h.snapshotFailures.Inc()
		return err
	}
	generatedAt := time.Now()
	snapshot := &metricsSnapshot{generatedAt: generatedAt, plain: plain.Bytes(), gzip: compressed.Bytes()}
	h.snapshotBuildDuration.Set(time.Since(started).Seconds())
	h.snapshotPlainBytes.Set(float64(len(snapshot.plain)))
	h.snapshotGzipBytes.Set(float64(len(snapshot.gzip)))
	h.snapshotGenerated.Set(float64(generatedAt.UnixNano()) / 1e9)
	h.snapshot.Store(snapshot)
	return nil
}

// innerHandler is used to create both the one unfiltered http.Handler to be
// wrapped by the outer handler and also the filtered handlers created on the
// fly. The former is accomplished by calling innerHandler without any arguments
// (in which case it will log all the collectors enabled via command-line
// flags).
func (h *handler) innerHandler(filters ...string) (http.Handler, error) {
	nc, err := collector.NewNodeCollector(h.logger, filters...)
	if err != nil {
		return nil, fmt.Errorf("couldn't create collector: %s", err)
	}

	// Only log the creation of an unfiltered handler, which should happen
	// only once upon startup.
	if len(filters) == 0 {
		level.Info(h.logger).Log("msg", "Enabled collectors")
		collectors := []string{}
		for n := range nc.Collectors {
			collectors = append(collectors, n)
		}
		sort.Strings(collectors)
		for _, c := range collectors {
			level.Info(h.logger).Log("collector", c)
		}
	}

	r := prometheus.NewRegistry()
	r.MustRegister(version.NewCollector("node_exporter"))
	if err := r.Register(nc); err != nil {
		return nil, fmt.Errorf("couldn't register node collector: %s", err)
	}
	gatherer := prometheus.Gatherers{h.exporterMetricsRegistry, r}
	if len(filters) == 0 {
		h.unfilteredGatherer = gatherer
	}
	handler := promhttp.HandlerFor(
		gatherer,
		promhttp.HandlerOpts{
			ErrorLog:            stdlog.New(log.NewStdlibAdapter(level.Error(h.logger)), "", 0),
			ErrorHandling:       promhttp.ContinueOnError,
			MaxRequestsInFlight: h.maxRequests,
			Registry:            h.exporterMetricsRegistry,
		},
	)
	return handler, nil
}

func main() {
	var (
		metricsPath = kingpin.Flag(
			"web.telemetry-path",
			"Path under which to expose metrics.",
		).Default("/metrics").String()
		disableExporterMetrics = kingpin.Flag(
			"web.disable-exporter-metrics",
			"Exclude metrics about the exporter itself (promhttp_*, process_*, go_*).",
		).Bool()
		maxRequests = kingpin.Flag(
			"web.max-requests",
			"Maximum number of parallel scrape requests. Use 0 to disable.",
		).Default("40").Int()
		disableDefaultCollectors = kingpin.Flag(
			"collector.disable-defaults",
			"Set all collectors to disabled by default.",
		).Default("false").Bool()
		maxProcs = kingpin.Flag(
			"runtime.gomaxprocs", "The target number of CPUs Go will run on (GOMAXPROCS)",
		).Envar("GOMAXPROCS").Default("1").Int()
		unixSocket = kingpin.Flag(
			"web.unix-socket",
			"Additional Unix socket on which to expose metrics, dashboard and dashboard API.",
		).Default("").String()
		toolkitFlags = kingpinflag.AddFlags(kingpin.CommandLine, ":9100")
	)

	promlogConfig := &promlog.Config{}
	flag.AddFlags(kingpin.CommandLine, promlogConfig)
	kingpin.Version(version.Print("node_exporter"))
	kingpin.CommandLine.UsageWriter(os.Stdout)
	kingpin.HelpFlag.Short('h')
	kingpin.Parse()
	logger := promlog.New(promlogConfig)

	if *disableDefaultCollectors {
		collector.DisableDefaultCollectors()
	}
	level.Info(logger).Log("msg", "Starting node_exporter", "version", version.Info())
	level.Info(logger).Log("msg", "Build context", "build_context", version.BuildContext())
	if user, err := user.Current(); err == nil && user.Uid == "0" {
		level.Warn(logger).Log("msg", "Node Exporter is running as root user. This exporter is designed to run as unprivileged user, root is not required.")
	}
	runtime.GOMAXPROCS(*maxProcs)
	level.Debug(logger).Log("msg", "Go MAXPROCS", "procs", runtime.GOMAXPROCS(0))

	metricsHandler := newHandler(!*disableExporterMetrics, *maxRequests, logger)
	var metricsHTTPHandler http.Handler = metricsHandler
	if metricsHandler.includeExporterMetrics {
		// Instrument the outer handler so cached and filtered scrapes are both
		// counted exactly once.
		metricsHTTPHandler = promhttp.InstrumentMetricHandler(metricsHandler.exporterMetricsRegistry, metricsHandler)
	}
	http.Handle(*metricsPath, metricsHTTPHandler)
	dashboard := newDashboardSampler(metricsHandler)
	startPrometheusRegistration(dashboard.storage.status().PrometheusRegisterURL, logger)
	dashboard.sample()
	go dashboard.run()
	http.Handle("/api/dashboard/history", http.HandlerFunc(dashboard.serveHistory))
	http.Handle("/api/dashboard/config", http.HandlerFunc(dashboard.serveConfig))
	if *metricsPath != "/" {
		landingConfig := web.LandingConfig{
			Name:        "Node Exporter",
			Description: "Prometheus Node Exporter",
			Version:     version.Info(),
			Links: []web.LandingLinks{
				{
					Address: *metricsPath,
					Text:    "Metrics",
				},
			},
		}
		landingPage, err := web.NewLandingPage(landingConfig)
		if err != nil {
			level.Error(logger).Log("err", err)
			os.Exit(1)
		}
		http.Handle("/", landingPage)
	}

	if *unixSocket != "" {
		go func() {
			if err := listenAndServeUnix(&http.Server{}, *unixSocket); err != nil && err != http.ErrServerClosed {
				level.Error(logger).Log("msg", "Unix socket server stopped", "err", err)
			}
		}()
	}
	server := &http.Server{}
	if err := web.ListenAndServe(server, toolkitFlags, logger); err != nil {
		level.Error(logger).Log("err", err)
		os.Exit(1)
	}
}

func listenAndServeUnix(server *http.Server, socketPath string) error {
	if err := os.Remove(socketPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale unix socket: %w", err)
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen on unix socket %q: %w", socketPath, err)
	}
	defer listener.Close()
	defer os.Remove(socketPath)
	// nginx runs outside the application service account on UGOS. The socket
	// must therefore be connectable by the local reverse proxy.
	if err := os.Chmod(socketPath, 0666); err != nil {
		return fmt.Errorf("set unix socket permissions: %w", err)
	}
	return server.Serve(listener)
}
