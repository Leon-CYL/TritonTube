package web

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type recordingContentService struct {
	mu         sync.Mutex
	files      map[string][]byte
	batchSizes []int
}

func (service *recordingContentService) DeleteVideo(ctx context.Context, videoID string) error {
	service.mu.Lock()
	defer service.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for key := range service.files {
		if strings.HasPrefix(key, videoID+"/") {
			delete(service.files, key)
		}
	}
	return nil
}

func (service *recordingContentService) Read(context.Context, string, string) ([]byte, error) {
	return nil, nil
}

func (service *recordingContentService) Write(ctx context.Context, videoID, filename string, data []byte) error {
	_, err := service.WriteBatch(ctx, []ContentFile{{VideoID: videoID, Filename: filename, Data: data}})
	return err
}

func (service *recordingContentService) WriteBatch(ctx context.Context, files []ContentFile) (int, error) {
	service.mu.Lock()
	defer service.mu.Unlock()
	service.batchSizes = append(service.batchSizes, len(files))
	for _, file := range files {
		service.files[file.VideoID+"/"+file.Filename] = append([]byte(nil), file.Data...)
	}
	return len(files), nil
}

func TestStoreDASHFilesUsesBoundedBatches(t *testing.T) {
	dashDir := t.TempDir()
	const fileCount = uploadWorkerLimit*uploadBatchSize + 7
	for index := range fileCount {
		filename := fmt.Sprintf("chunk-%05d.m4s", index)
		if err := os.WriteFile(filepath.Join(dashDir, filename), []byte(filename), 0644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	entries, err := os.ReadDir(dashDir)
	if err != nil {
		t.Fatalf("read fixture directory: %v", err)
	}

	content := &recordingContentService{files: make(map[string][]byte)}
	server := &server{contentService: content}
	written, expected, err := server.storeDASHFiles(t.Context(), "video", dashDir, entries)
	if err != nil {
		t.Fatalf("storeDASHFiles failed: %v", err)
	}
	if written != fileCount || expected != fileCount {
		t.Fatalf("counts = written %d expected %d, want %d", written, expected, fileCount)
	}
	if len(content.files) != fileCount {
		t.Fatalf("stored files = %d, want %d", len(content.files), fileCount)
	}
	for _, size := range content.batchSizes {
		if size < 1 || size > uploadBatchSize {
			t.Fatalf("batch size = %d, want 1..%d", size, uploadBatchSize)
		}
	}
}

type readyMetadata struct{ VideoMetadataService }

func (readyMetadata) Read(context.Context, string) (*VideoMetadata, error) {
	return &VideoMetadata{Status: VideoReady}, nil
}

type failedContentRead struct {
	VideoContentService
	err error
}

func (c failedContentRead) Read(context.Context, string, string) ([]byte, error) { return nil, c.err }

func TestContentErrorResponses(t *testing.T) {
	for _, tc := range []struct {
		code codes.Code
		want int
	}{
		{codes.InvalidArgument, 400}, {codes.NotFound, 404},
		{codes.AlreadyExists, 409}, {codes.FailedPrecondition, 409},
		{codes.ResourceExhausted, 503}, {codes.Unavailable, 503}, {codes.Canceled, 503},
		{codes.DeadlineExceeded, 504}, {codes.Internal, 500}, {codes.Unknown, 500},
	} {
		t.Run(tc.code.String(), func(t *testing.T) {
			err := fmt.Errorf("read: %w", status.Error(tc.code, "private storage detail"))
			s := NewServer(readyMetadata{}, failedContentRead{err: err})
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/content/video/segment.m4s", nil))
			if w.Code != tc.want || strings.TrimSpace(w.Body.String()) != http.StatusText(tc.want) {
				t.Fatalf("got %d %q, want %d with standard status text", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestContentStorageConnectionErrors(t *testing.T) {
	// Replica lookup requires three distinct addresses before any dial.
	stalled := []string{stalledEndpoint(t), stalledEndpoint(t), stalledEndpoint(t)}
	var offline []net.Listener
	var refused []string
	for range 3 {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		offline = append(offline, listener)
		refused = append(refused, listener.Addr().String())
	}
	for _, listener := range offline {
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name      string
		addresses []string
		want      int
	}{
		{"connection refused", refused, http.StatusServiceUnavailable},
		{"handshake stalled", stalled, http.StatusGatewayTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			content := NewNetworkVideoContentService(tc.addresses)
			defer content.Close()
			s := NewServer(readyMetadata{}, content)
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/content/video/chunk.m4s", nil))
			if w.Code != tc.want {
				t.Fatalf("status %d, want %d", w.Code, tc.want)
			}
		})
	}
}
