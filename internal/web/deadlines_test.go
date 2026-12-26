package web

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"tritontube/internal/proto"

	"google.golang.org/grpc"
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

// A reachable primary can accept connections but fail to answer ReadFile.
type delayedReader struct {
	proto.UnimplementedVideoContentStorageServiceServer
	stalled atomic.Bool
	calls   atomic.Int32
}

func (d *delayedReader) ReadFile(ctx context.Context, _ *proto.ReadRequest) (*proto.ReadResponse, error) {
	d.calls.Add(1)
	if d.stalled.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &proto.ReadResponse{Data: []byte("ok")}, nil
}

func TestRepeatedReadsAfterRPCStall(t *testing.T) {
	t.Parallel()
	var addresses []string
	nodes := map[string]*delayedReader{}
	for range replicationFactor {
		lis, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := lis.Addr().String()
		addresses = append(addresses, addr)
		nodes[addr] = &delayedReader{}
		server := grpc.NewServer()
		proto.RegisterVideoContentStorageServiceServer(server, nodes[addr])
		t.Cleanup(server.Stop)
		go server.Serve(lis)
	}
	s := NewNetworkVideoContentService(addresses)
	defer s.Close()
	replicas, err := s.FindReplicas("clip/chunk")
	if err != nil {
		t.Fatal(err)
	}
	primary := nodes[replicas[0]]
	primary.stalled.Store(true)
	read := func() {
		t.Helper()
		data, err := s.Read(t.Context(), "clip", "chunk")
		if err != nil || string(data) != "ok" {
			t.Fatalf("read %q, %v", data, err)
		}
	}
	start := time.Now()
	read()
	first := time.Since(start)
	start = time.Now()
	for range 100 {
		read()
	}
	t.Logf("first read %v, next 100 reads %v", first, time.Since(start))
	if primary.calls.Load() != 1 {
		t.Fatalf("stalled primary received %d calls", primary.calls.Load())
	}
}
