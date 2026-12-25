package web

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

type slotMetadata struct{ VideoMetadataService }

func (slotMetadata) BeginUpload(context.Context, string) (int64, error)  { return 1, nil }
func (slotMetadata) FailUpload(context.Context, string, int64) error     { return nil }
func (slotMetadata) CompleteUpload(context.Context, string, int64) error { return nil }

func TestFFmpegSlots(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell")
	}
	dir := t.TempDir()
	t.Setenv("MARKERS", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Hold each process until its individual release marker exists.
	script := `#!/bin/sh
name=${2##*/}
: > "$MARKERS/$name"
while [ ! -f "$MARKERS/$name.release" ]; do sleep 0.02; done
if [ "$name" = first.mp4 ]; then echo private-diagnostic >&2; exit 1; fi
for manifest do :; done
echo dash > "$manifest"
`
	if err := os.WriteFile(filepath.Join(dir, "ffmpeg"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	storage := blockedUpload{started: make(chan struct{}, 3)}
	s := NewServer(slotMetadata{}, storage)
	start := func(name string) (context.CancelFunc, <-chan *httptest.ResponseRecorder) {
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		t.Cleanup(cancel)
		req := uploadRequest(t, ctx, name, nil)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			w := httptest.NewRecorder()
			s.handleUpload(w, req)
			done <- w
		}()
		return cancel, done
	}
	wait := func(done <-chan *httptest.ResponseRecorder) *httptest.ResponseRecorder {
		t.Helper()
		select {
		case w := <-done:
			return w
		case <-time.After(3 * time.Second):
			t.Fatal("upload did not finish")
			return nil
		}
	}
	started := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name+".mp4"))
		return err == nil
	}
	awaitStart := func(name string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for !started(name) {
			if time.Now().After(deadline) {
				t.Fatalf("%s did not start", name)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	release := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name+".mp4.release"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, first := start("first")
	cancelSecond, second := start("second")
	awaitStart("first")
	awaitStart("second")
	cancelWaiting, waiting := start("waiting")
	time.Sleep(100 * time.Millisecond)
	cancelWaiting()
	wait(waiting)
	if started("waiting") || len(s.ffmpegSlots) != 2 {
		t.Fatal("waiting request took a slot")
	}
	cancelThird, third := start("third")
	time.Sleep(100 * time.Millisecond)
	if started("third") {
		t.Fatal("third transcoder exceeded limit")
	}
	release("first")
	w := wait(first)
	if w.Code != http.StatusInternalServerError || strings.TrimSpace(w.Body.String()) != "Error generating DASH content" {
		t.Fatalf("unexpected failure response %d %q", w.Code, w.Body.String())
	}
	awaitStart("third")
	release("third")
	select {
	case <-storage.started:
		if len(s.ffmpegSlots) != 1 {
			t.Fatal("storage write retained FFmpeg slot")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("storage write never started")
	}
	cancelThird()
	cancelSecond()
	wait(third)
	wait(second)
	if len(s.ffmpegSlots) != 0 {
		t.Fatal("leaked FFmpeg slots")
	}
}

type failedUploadMetadata struct {
	slotMetadata
	err error
}

func (m failedUploadMetadata) FailUpload(context.Context, string, int64) error { return m.err }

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
		{"metadata unavailable", context.DeadlineExceeded, true},
		{"reservation replaced", errUploadReservationChanged, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service, clients := replicaFixture(t, expandedNodes, nil)
			replicas, err := service.FindReplicas("clip/manifest.mpd")
			if err != nil {
				t.Fatal(err)
			}
			clients[replicas[0]].writeErr = os.ErrPermission
			w := httptest.NewRecorder()
			NewServer(failedUploadMetadata{err: tc.err}, service).handleUpload(w, uploadRequest(t, t.Context(), "clip", nil))
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status %d", w.Code)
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
