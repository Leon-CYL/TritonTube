package storage

import (
	"context"
	"io/fs"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	storageBytes = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "tritontube_storage_bytes",
		Help: "Total regular file length in bytes on this node at the last successful scan, including checksum headers and excluding temporary writes.",
	})
	storageScanSuccess = promauto.NewGauge(prometheus.GaugeOpts{
		Name: "tritontube_storage_scan_success",
		Help: "Whether the most recent storage scan succeeded (1 for success, 0 otherwise).",
	})
	checksumFailures = promauto.NewCounter(prometheus.CounterOpts{
		Name: "tritontube_storage_checksum_failures_total",
		Help: "Total CRC32C mismatches detected while reading stored files.",
	})
)

func (ss *StorageServer) getStoredBytes(ctx context.Context) (int64, error) {
	var total int64

	err := filepath.WalkDir(ss.basePath, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if entry.IsDir() || strings.HasPrefix(entry.Name(), temporaryFilePrefix) {
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		if info.Mode().IsRegular() {
			total += info.Size()
		}

		return nil
	})

	return total, err
}

func (ss *StorageServer) runStorageMetrics(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		total, err := ss.getStoredBytes(ctx)

		if err == nil {
			storageBytes.Set(float64(total))
			storageScanSuccess.Set(1)
		} else {
			storageScanSuccess.Set(0)

			if ctx.Err() == nil {
				log.Printf("Storage metrics scan failed: %v", err)
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// StartMetrics serves Prometheus metrics and samples storage until stopped.
func (ss *StorageServer) StartMetrics(address string) (func(), error) {
	lis, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())

	httpServer := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)
		ss.runStorageMetrics(ctx)
	}()

	go func() {
		if err := httpServer.Serve(lis); err != nil && err != http.ErrServerClosed {
			log.Printf("Storage metrics server failed: %v", err)
		}
	}()

	stop := func() {
		cancel()

		shutdownCtx, cancelShutdown := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelShutdown()

		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			httpServer.Close()
		}

		<-done
	}

	return stop, nil
}
