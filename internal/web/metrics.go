package web

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var httpRequests = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "tritontube_http_requests_total",
		Help: "Total HTTP requests processed",
	},
	[]string{"route", "method", "code"},
)

var httpRequestDuration = promauto.NewHistogramVec(
	prometheus.HistogramOpts{
		Name:    "tritontube_http_request_duration_seconds",
		Help:    "HTTP request processing duration",
		Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
	},
	[]string{"route"},
)

var replicaFailovers = promauto.NewCounter(
	prometheus.CounterOpts{
		Name: "tritontube_replica_failovers_total",
		Help: "Successful reads from backup replicas",
	},
)

var replicaReadFailures = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "tritontube_replica_read_failures_total",
		Help: "Failed replica read attempts",
	},
	[]string{"code"},
)

var activeTranscodeWorkers = promauto.NewGauge(
	prometheus.GaugeOpts{
		Name: "tritontube_transcode_workers_active",
		Help: "Number of workers currently processing jobs",
	},
)

var transcodeJobs = promauto.NewCounterVec(
	prometheus.CounterOpts{
		Name: "tritontube_transcode_jobs_total",
		Help: "Completed job processing attempts by outcome",
	},
	[]string{"result"},
)

var transcodeDuration = promauto.NewHistogram(
	prometheus.HistogramOpts{
		Name:    "tritontube_transcode_duration_seconds",
		Help:    "FFmpeg transcoding duration",
		Buckets: []float64{1, 2, 5, 10, 20, 30, 60, 120, 300, 600, 900},
	},
)

var transcodeQueueWait = promauto.NewHistogram(
	prometheus.HistogramOpts{
		Name:    "tritontube_transcode_queue_wait_seconds",
		Help:    "Time between job submission and processing",
		Buckets: []float64{0.1, 0.5, 1, 5, 10, 30, 60, 120, 300, 600},
	},
)

var storageBytes = promauto.NewGauge(
	prometheus.GaugeOpts{
		Name: "tritontube_storage_bytes",
		Help: "Total size of stored files in bytes",
	},
)

var checksumFailures = promauto.NewCounter(
	prometheus.CounterOpts{
		Name: "tritontube_storage_checksum_failures_total",
		Help: "Total CRC32C checksum mismatches",
	},
)

var storageScanSuccess = promauto.NewGauge(
	prometheus.GaugeOpts{
		Name: "tritontube_storage_scan_success",
		Help: "Whether the latest storage size scan succeeded",
	},
)

func instrumentHTTP(route string, handler http.HandlerFunc) http.Handler {
	labels := prometheus.Labels{"route": route}

	return promhttp.InstrumentHandlerCounter(
		httpRequests.MustCurryWith(labels),
		promhttp.InstrumentHandlerDuration(
			httpRequestDuration.MustCurryWith(labels),
			handler,
		),
	)
}

func registerCacheMetrics(cache *CachedContentService) {
	prometheus.MustRegister(
		prometheus.NewCounterFunc(
			prometheus.CounterOpts{
				Name: "tritontube_cache_hits_total",
				Help: "Total Redis cache hits",
			},
			func() float64 { return float64(cache.Stats().Hits) },
		),
		prometheus.NewCounterFunc(
			prometheus.CounterOpts{
				Name: "tritontube_cache_misses_total",
				Help: "Total Redis cache misses",
			},
			func() float64 { return float64(cache.Stats().Misses) },
		),
		prometheus.NewCounterFunc(
			prometheus.CounterOpts{
				Name: "tritontube_cache_errors_total",
				Help: "Total Redis cache errors",
			},
			func() float64 { return float64(cache.Stats().Errors) },
		),
	)
}

// RegisterMetrics registers live gauges and cache counters once at startup.
func (s *server) RegisterMetrics() {
	prometheus.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "tritontube_transcode_queue_depth",
			Help: "Number of queued transcoding jobs",
		}, func() float64 { return float64(len(s.jobQueue.jobs)) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "tritontube_transcode_slots_reserved",
			Help: "Queue capacity occupied by staging and queued uploads",
		}, func() float64 { return float64(len(s.jobQueue.slots)) }),
	)
	if cache, ok := s.contentService.(*CachedContentService); ok {
		registerCacheMetrics(cache)
	}
}
