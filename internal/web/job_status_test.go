package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

type jobMetadataStub struct {
	VideoMetadataService
	video *VideoMetadata
}

func (m jobMetadataStub) Read(_ context.Context, id string) (*VideoMetadata, error) {
	if m.video == nil || id != m.video.Id {
		return nil, nil
	}
	return m.video, nil
}

func TestJobStatus(t *testing.T) {
	const id = "lecture #1?<clip>"
	path := "/jobs/" + url.PathEscape(id)
	for _, tc := range []struct {
		state, want VideoStatus
		message     string
	}{
		{VideoUploading, VideoUploading, "Processing"},
		{VideoFailed, VideoFailed, "Upload failed"},
		{VideoReady, VideoReady, "Watch video"},
		{"", VideoReady, "Watch video"},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			s := NewServer(jobMetadataStub{video: &VideoMetadata{Id: id, Status: tc.state}}, nil)
			get := func(target string) *httptest.ResponseRecorder {
				w := httptest.NewRecorder()
				s.mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, target, nil))
				if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("unexpected status %d or headers %v", w.Code, w.Header())
				}
				return w
			}
			w := get(path + "?format=json")
			var data JobStatusData
			if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
				t.Fatal(err)
			}
			want := JobStatusData{VideoID: id, Status: tc.want}
			if tc.want == VideoReady {
				want.VideoURL = "/videos/" + url.PathEscape(id)
			}
			if data != want || w.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("unexpected JSON %s", w.Body.String())
			}
			if tc.want != VideoReady && strings.Contains(w.Body.String(), "video_url") {
				t.Fatal("exposed premature playback link")
			}
			html := get(path).Body.String()
			if !strings.Contains(html, tc.message) || strings.Contains(html, "<clip>") || strings.Contains(html, `http-equiv="refresh" content="2"`) != (tc.want == VideoUploading) || strings.Contains(html, "Watch video") != (tc.want == VideoReady) {
				t.Fatalf("unexpected HTML: %s", html)
			}
		})
	}
}

func TestJobStatusErrors(t *testing.T) {
	s := NewServer(jobMetadataStub{}, nil)
	for path, want := range map[string]int{"/jobs/": 400, "/jobs/a/b": 400, "/jobs/a%5Cb": 400, "/jobs/missing": 404} {
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Errorf("%s: got %d, want %d", path, w.Code, want)
		}
	}
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, httptest.NewRequest("POST", "/jobs/clip", nil))
	if w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Fatalf("unexpected method response %d %v", w.Code, w.Header())
	}
}

func TestUploadJobLocation(t *testing.T) {
	for accept, want := range map[string]int{"text/html,application/xhtml+xml": 303, "application/json": 202} {
		t.Run(accept, func(t *testing.T) {
			s := NewServer(&uploadTestMetadata{status: make(map[string]VideoStatus)}, nil)
			// Inspect the accepted job before a worker can consume it.
			req := uploadRequest(t, t.Context(), "clip #1", nil)
			req.Header.Set("Accept", accept)
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, req)
			s.jobQueue.close()
			job, ok := s.jobQueue.next()
			if !ok {
				t.Fatalf("no job, HTTP %d", w.Code)
			}
			defer os.RemoveAll(job.uploadDir)
			if w.Code != want || w.Header().Get("Location") != "/jobs/clip%20%231" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("unexpected response %d %v", w.Code, w.Header())
			}
		})
	}
}
