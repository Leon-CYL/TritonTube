package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"tritontube/internal/proto"
)

func TestStoredBytes(t *testing.T) {
	s := newServer(t)
	dir := filepath.Join(s.basePath, "video")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	data := []byte("segment")
	if err := writeChecksummedFile(filepath.Join(dir, "chunk.m4s"), data); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{temporaryFilePrefix + "pending": "ignored", "leftover": "abc"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	size, err := s.getStoredBytes(t.Context())
	if err != nil || size != int64(checksumSize+len(data)+3) {
		t.Fatalf("stored bytes: %d, error: %v", size, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.getStoredBytes(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled scan: %v", err)
	}
}

func TestChecksumFailureMetric(t *testing.T) {
	registry := prometheus.NewRegistry()
	registry.MustRegister(checksumFailures)
	count := func() float64 {
		metrics, err := registry.Gather()
		if err != nil {
			t.Fatal(err)
		}
		return metrics[0].Metric[0].GetCounter().GetValue()
	}
	s := newServer(t)
	ctx := t.Context()
	req := &proto.ReadRequest{VideoId: "video", Filename: "chunk"}
	if _, err := s.WriteFile(ctx, &proto.WriteRequest{VideoId: req.VideoId, Filename: req.Filename, Data: []byte("data")}); err != nil {
		t.Fatal(err)
	}
	before := count()
	if _, err := s.ReadFile(ctx, req); err != nil || count() != before {
		t.Fatalf("healthy read: %v", err)
	}
	raw := encodeStoredFile([]byte("data"))
	raw[checksumSize] ^= 1
	if err := os.WriteFile(filepath.Join(s.basePath, req.VideoId, req.Filename), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadFile(ctx, req); err == nil || count() != before+1 {
		t.Fatalf("single read: %v, counter %v", err, count())
	}
	if _, err := s.ReadFiles(ctx, &proto.BatchReadRequest{Requests: []*proto.ReadRequest{req}}); err == nil || count() != before+2 {
		t.Fatalf("batch read: %v, counter %v", err, count())
	}
}
