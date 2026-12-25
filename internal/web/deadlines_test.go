package web

import (
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"tritontube/internal/proto"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Leave connections in the listen queue so the peer never completes a handshake.
func stalledEndpoint(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l.Addr().String()
}

func TestStorageReadinessDeadline(t *testing.T) {
	t.Parallel()
	s := NewNetworkVideoContentService([]string{stalledEndpoint(t), stalledEndpoint(t), stalledEndpoint(t)})
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), storageDialTimeout+3*time.Second)
	defer cancel()
	err := s.Write(ctx, "video", "segment", nil)
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("expected dial deadline before parent expired, got %v (parent %v)", err, ctx.Err())
	}
}

func TestMetadataDeadline(t *testing.T) {
	t.Parallel()
	s, err := NewEtcdVideoMetadataService([]string{stalledEndpoint(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), metadataTimeout+3*time.Second)
	defer cancel()
	_, err = s.Read(ctx, "video")
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Fatalf("expected metadata deadline before parent expired, got %v (parent %v)", err, ctx.Err())
	}
}

type fallbackStorage struct{ VideoContentService }

func (fallbackStorage) Read(ctx context.Context, video, filename string) ([]byte, error) {
	return []byte("segment"), ctx.Err()
}

func TestRedisTimeoutFallsBackToStorage(t *testing.T) {
	t.Parallel()
	client := redis.NewClient(&redis.Options{Addr: stalledEndpoint(t), ContextTimeoutEnabled: true, MaxRetries: -1, DialerRetries: 1})
	defer client.Close()
	cache := NewCachedContentService(fallbackStorage{}, client, time.Minute)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	data, err := cache.Read(ctx, "video", "chunk.m4s")
	if err != nil || string(data) != "segment" || cache.Stats().Errors != 2 || ctx.Err() != nil {
		t.Fatalf("fallback: %q, %v, stats %+v, parent %v", data, err, cache.Stats(), ctx.Err())
	}
}

type blockedUpload struct {
	VideoContentService
	started chan struct{}
}

func (b blockedUpload) DeleteVideo(ctx context.Context, _ string) error {
	return ctx.Err()
}

func (b blockedUpload) WriteBatch(ctx context.Context, files []ContentFile) (int, error) {
	b.started <- struct{}{}
	<-ctx.Done()
	return 0, ctx.Err()
}

func TestUploadCancellationUnblocksDispatch(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "chunk"), []byte("data"), 0600); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	entries := make([]os.DirEntry, uploadBatchSize*(uploadWorkerLimit+2))
	for i := range entries {
		entries[i] = files[0]
	}
	b := blockedUpload{started: make(chan struct{}, uploadWorkerLimit+2)}
	s := server{contentService: b}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := s.storeDASHFiles(ctx, "video", dir, entries)
		done <- err
	}()
	select {
	case <-b.started:
		cancel()
	case <-time.After(3 * time.Second):
		t.Fatal("workers did not start")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || len(b.started) >= uploadWorkerLimit {
			t.Fatalf("unexpected cancellation result %v, %d batches started", err, len(b.started)+1)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("dispatch blocked after cancellation")
	}
}

type uploadReservation struct {
	VideoMetadataService
	failed bool
}

func (*uploadReservation) BeginUpload(context.Context, string) (int64, error) { return 1, nil }
func (m *uploadReservation) FailUpload(ctx context.Context, _ string, _ int64) error {
	_, bounded := ctx.Deadline()
	m.failed = bounded && ctx.Err() == nil
	return ctx.Err()
}

func TestRequestCancellationStopsTranscoding(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell")
	}
	dir := t.TempDir()
	marker := filepath.Join(dir, "started")
	t.Setenv("STARTED", marker)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\n: > \"$STARTED\"\nexec sleep 10\n"), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req := uploadRequest(t, ctx, "clip", nil)
	metadata := &uploadReservation{}
	s := NewServer(metadata, &recordingContentService{})
	done := make(chan struct{})
	go func() { defer close(done); s.handleUpload(httptest.NewRecorder(), req) }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("transcoder did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
		if len(s.ffmpegSlots) != 0 {
			t.Fatal("canceled transcoder retained its slot")
		}
		if !metadata.failed {
			t.Fatal("failed upload cleanup did not get a live bounded context")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("transcoder continued after cancellation")
	}
}

func TestQueuedMigrationCancellation(t *testing.T) {
	s := NewNetworkVideoContentService(testStorageNodes)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// Hold a reader until the removal queues for exclusive access.
	s.membershipMu.RLock()
	done := make(chan error, 1)
	go func() {
		_, err := s.RemoveNode(ctx, &proto.RemoveNodeRequest{NodeAddress: testStorageNodes[0]})
		done <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for s.membershipMu.TryRLock() {
		s.membershipMu.RUnlock()
		if time.Now().After(deadline) {
			cancel()
			s.membershipMu.RUnlock()
			t.Fatal("removal did not queue for the membership lock")
		}
		runtime.Gosched()
	}
	cancel()
	s.membershipMu.RUnlock()

	var err error
	select {
	case err = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled removal did not finish after the lock was released")
	}
	if status.Code(err) != codes.Canceled || len(s.storageServers) != len(testStorageNodes) {
		t.Fatalf("canceled removal: %v, ring %v", err, s.storageServers)
	}
}
