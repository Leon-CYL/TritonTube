package web

import (
	"bytes"
	"context"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
)

func uploadRequest(t *testing.T, ctx context.Context, name string, data []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("file", name+".mp4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, "POST", "/upload", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req
}

type uploadTestMetadata struct {
	VideoMetadataService
	mu               sync.Mutex
	status           map[string]VideoStatus
	failErr          error
	failureAttempted bool
}

func (m *uploadTestMetadata) BeginUpload(_ context.Context, id string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.status[id]; ok {
		return 0, ErrVideoExists
	}
	m.status[id] = VideoUploading
	return 42, nil
}

func (m *uploadTestMetadata) CompleteUpload(ctx context.Context, id string, revision int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision != 42 || ctx.Err() != nil {
		return errUploadReservationChanged
	}
	m.status[id] = VideoReady
	return nil
}

func (m *uploadTestMetadata) FailUpload(ctx context.Context, id string, revision int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failureAttempted = true
	if m.failErr != nil {
		return m.failErr
	}
	if _, ok := ctx.Deadline(); !ok || ctx.Err() != nil || revision != 42 {
		return errUploadReservationChanged
	}
	m.status[id] = VideoFailed
	return nil
}

func startUploadTest(t *testing.T, content VideoContentService) (*server, *uploadTestMetadata) {
	t.Helper()
	metadata := &uploadTestMetadata{status: make(map[string]VideoStatus)}
	s := NewServer(metadata, content)
	s.StartTranscodeWorkers()
	t.Cleanup(func() {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_ = s.StopTranscodeWorkers(ctx)
	})
	return s, metadata
}

func submitUpload(t *testing.T, s *server, id string, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel() // Simulate disconnect as soon as HTTP returns.
	w := httptest.NewRecorder()
	s.handleUpload(w, uploadRequest(t, ctx, id, []byte("video")))
	if w.Code != want {
		t.Fatalf("%s: got %d %q, want %d", id, w.Code, w.Body.String(), want)
	}
	if want == http.StatusAccepted && w.Body.String() != "Video "+id+" accepted for transcoding\n" {
		t.Fatal(w.Body.String())
	}
}

func drainUploads(t *testing.T, s *server) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := s.StopTranscodeWorkers(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncUploadLifecycle(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell")
	}
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", abort), func(t *testing.T) {
			dir := t.TempDir()
			staged := t.TempDir()
			t.Setenv("TMPDIR", staged)
			t.Setenv("MARKERS", dir)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			script := `#!/bin/sh
name=${2##*/}
echo "$2" > "$MARKERS/$name"
while [ ! -f "$MARKERS/release" ]; do sleep 0.02; done
[ "$name" != invalid.mp4 ] || exit 1
for manifest do :; done
cat "$2" > "$manifest"
`
			if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			service, clients := replicaFixture(t, testStorageNodes, nil)
			s, m := startUploadTest(t, service)
			for _, id := range []string{"first", "second"} {
				submitUpload(t, s, id, http.StatusAccepted)
				deadline := time.Now().Add(3 * time.Second)
				for {
					if _, err := os.Stat(filepath.Join(dir, id+".mp4")); err == nil {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("worker did not start", id)
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
			submitUpload(t, s, "first", http.StatusConflict)
			for i := 0; i < transcodeQueueCapacity; i++ {
				id := fmt.Sprintf("queued%d", i)
				if i == 0 {
					id = "invalid"
				}
				submitUpload(t, s, id, http.StatusAccepted)
			}
			// Even an unparseable request is rejected before parsing at capacity.
			w := httptest.NewRecorder()
			s.handleUpload(w, httptest.NewRequest("POST", "/upload", nil))
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "5" {
				t.Fatal("missing queue backpressure")
			}
			if abort {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				if err := s.StopTranscodeWorkers(ctx); err != context.Canceled {
					t.Fatalf("stop: %v", err)
				}
			} else {
				if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
					t.Fatal(err)
				}
				drainUploads(t, s)
			}
			if len(m.status) != 2+transcodeQueueCapacity {
				t.Fatal(m.status)
			}
			for id, state := range m.status {
				want := VideoReady
				if abort || id == "invalid" {
					want = VideoFailed
				}
				if state != want {
					t.Fatalf("%s: got %s, want %s", id, state, want)
				}
			}
			for addr, client := range clients {
				if len(client.deletedVideos) != 0 {
					t.Fatal("deleted replicas before storage was attempted")
				}
				want := 1 + transcodeQueueCapacity
				if abort || addr == fourthNode {
					want = 0
				}
				if len(client.writeRequests) != want {
					t.Fatalf("%s got %d writes, want %d", addr, len(client.writeRequests), want)
				}
			}
			if files, err := os.ReadDir(staged); err != nil || len(files) != 0 {
				t.Fatalf("staging cleanup: %v, %v", files, err)
			}
			submitUpload(t, s, "closed", http.StatusServiceUnavailable)
		})
	}
}

func TestZeroCountReplicaWriteFailureCleansAllNodes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte("#!/bin/sh\nfor manifest do :; done\necho dash > \"$manifest\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		err     error
		cleanup bool
	}{
		{"recorded", nil, true},
		{"metadata unavailable", context.DeadlineExceeded, false},
		{"reservation replaced", errUploadReservationChanged, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, clients := replicaFixture(t, expandedNodes, nil)
			replicas, err := service.FindReplicas("clip/manifest.mpd")
			if err != nil {
				t.Fatal(err)
			}
			clients[replicas[0]].writeErr = os.ErrPermission
			server, metadata := startUploadTest(t, service)
			metadata.failErr = tc.err
			submitUpload(t, server, "clip", http.StatusAccepted)
			drainUploads(t, server)
			if !metadata.failureAttempted || tc.cleanup && metadata.status["clip"] != VideoFailed {
				t.Fatal("failed write did not trigger failure handling")
			}
			for _, addr := range replicas {
				if len(clients[addr].writeRequests) != 1 {
					t.Fatalf("missing write to %s", addr)
				}
			}
			for addr, c := range clients {
				if !tc.cleanup {
					if len(c.deletedVideos) != 0 {
						t.Fatalf("deleted replacement on %s", addr)
					}
					continue
				}
				if len(c.deletedVideos) != 1 || c.deletedVideos[0] != "clip" {
					t.Fatalf("cleanup on %s: %v", addr, c.deletedVideos)
				}
			}
		})
	}
}
