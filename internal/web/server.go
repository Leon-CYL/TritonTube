package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	uploadWorkerLimit = 64
	uploadBatchSize   = 4

	maxUploadSize       = 512 * 1024 * 1024 // 512 MiB
	maxMultipartMemory  = 8 * 1024 * 1024   // 8 MiB
	maxConcurrentFFmpeg = 2
)

type server struct {
	Addr         string
	Port         int
	jobQueue     *transcodeQueue
	workerCancel context.CancelFunc
	workerDone   chan struct{}

	metadataService VideoMetadataService
	contentService  VideoContentService

	mux        *http.ServeMux
	httpServer *http.Server

	requestMu sync.Mutex
	requestWG sync.WaitGroup
	draining  bool
}

type VideoData struct {
	Id         string
	EscapedId  string
	UploadTime string
}

func durationMilliseconds(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}

func workerSetting(name string, fallback, maximum int) int {
	value, err := strconv.Atoi(os.Getenv(name))
	if err != nil || value < 1 || value > maximum {
		return fallback
	}
	return value
}

func NewServer(
	metadataService VideoMetadataService,
	contentService VideoContentService,
) *server {
	mux := http.NewServeMux()
	s := &server{
		metadataService: metadataService,
		contentService:  contentService,
		mux:             mux,
		jobQueue:        newTranscodeQueue(workerSetting("TRANSCODE_QUEUE_CAPACITY", transcodeQueueCapacity, 1024)),
	}

	mux.Handle("/metrics", promhttp.Handler())
	mux.Handle("/upload", instrumentHTTP("/upload", s.handleUpload))
	mux.Handle("/jobs/", instrumentHTTP("/jobs/", s.handleJobStatus))
	mux.Handle("/videos/", instrumentHTTP("/videos/", s.handleVideo))
	mux.Handle("/content/", instrumentHTTP("/content/", s.handleVideoContent))
	mux.Handle("/", instrumentHTTP("/", s.handleIndex))

	s.httpServer = &http.Server{
		Handler: s.trackRequests(mux),
	}
	return s
}

func (s *server) Start(lis net.Listener) error {
	return s.httpServer.Serve(lis)
}

func (s *server) trackRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requestMu.Lock()
		if s.draining {
			s.requestMu.Unlock()
			http.Error(w, "Server is shutting down", http.StatusServiceUnavailable)
			return
		}
		s.requestWG.Add(1)
		s.requestMu.Unlock()
		defer s.requestWG.Done()
		next.ServeHTTP(w, r)
	})
}

func (s *server) Shutdown(ctx context.Context) error {
	s.requestMu.Lock()
	s.draining = true
	s.requestMu.Unlock()
	return s.httpServer.Shutdown(ctx)
}

func (s *server) ForceClose() error {
	return s.httpServer.Close()
}

// WaitForHandlers runs after Shutdown has stopped new handler registrations.
func (s *server) WaitForHandlers(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.requestWG.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func grpcToHTTPStatus(err error) int {
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	if errors.Is(err, context.Canceled) {
		return http.StatusServiceUnavailable
	}
	switch status.Code(err) {
	case codes.InvalidArgument:
		return http.StatusBadRequest
	case codes.NotFound:
		return http.StatusNotFound
	case codes.AlreadyExists, codes.FailedPrecondition:
		return http.StatusConflict
	case codes.Unavailable, codes.ResourceExhausted, codes.Canceled:
		return http.StatusServiceUnavailable
	case codes.DeadlineExceeded:
		return http.StatusGatewayTimeout
	default:
		return http.StatusInternalServerError
	}
}

func writeServiceError(w http.ResponseWriter, r *http.Request, operation string, err error) {
	log.Printf("%s failed: %v", operation, err)
	if r.Context().Err() == context.Canceled {
		return
	}
	code := grpcToHTTPStatus(err)
	http.Error(w, http.StatusText(code), code)
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	videos, err := s.metadataService.List(r.Context())
	if err != nil {
		writeServiceError(w, r, "List videos", err)
		return
	}

	var videoList []VideoData
	for _, video := range videos {
		escapedId := url.PathEscape(video.Id)
		videoList = append(videoList, VideoData{
			Id:         video.Id,
			EscapedId:  escapedId,
			UploadTime: video.UploadedAt.Format("2006-01-02 15:04:05"),
		})
	}

	tmpl, err := template.New("index").Parse(indexHTML)
	if err != nil {
		http.Error(w, "Error parsing template", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)

	err = tmpl.Execute(w, videoList)
	if err != nil {
		log.Println("Error rendering template:", err)
		http.Error(w, "Failed to render template", http.StatusInternalServerError)
	}
}

func (s *server) handleUpload(w http.ResponseWriter, r *http.Request) {
	uploadStart := time.Now()
	videoId := "unknown"
	defer func() {
		log.Printf("Upload total time: video=%s duration=%.3f ms", videoId, durationMilliseconds(time.Since(uploadStart)))
	}()

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if !s.jobQueue.tryReserve() {
		w.Header().Set("Retry-After", "5")
		http.Error(w, "Transcoding queue is full or unavailable", http.StatusServiceUnavailable)
		return
	}

	submitted := false

	defer func() {
		if !submitted {
			s.jobQueue.release()
		}
	}()

	r.Body = http.MaxBytesReader(w, r.Body, maxUploadSize+1024*1024)

	if err := r.ParseMultipartForm(maxMultipartMemory); err != nil {
		var sizeErr *http.MaxBytesError

		if errors.As(err, &sizeErr) {
			http.Error(w, "Upload exceeds maximum size", http.StatusRequestEntityTooLarge)
			return
		}

		http.Error(w, "Invalid multipart form", http.StatusBadRequest)
		return
	}

	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}

	file, header, err := r.FormFile("file")
	if err != nil {
		http.Error(w, "Error retrieving file", http.StatusBadRequest)
		return
	}
	defer file.Close()

	if header.Size > maxUploadSize {
		http.Error(w, "Video exceeds 512 MiB limit", http.StatusRequestEntityTooLarge)
		return
	}

	videoId = strings.TrimSuffix(header.Filename, filepath.Ext(header.Filename))

	if videoId == "" || videoId == "." || videoId == ".." || strings.ContainsAny(videoId, `/\`) {
		http.Error(w, "Invalid video ID", http.StatusBadRequest)
		return
	}

	start := time.Now()
	revision, err := s.metadataService.BeginUpload(r.Context(), videoId)

	if errors.Is(err, ErrVideoExists) {
		http.Error(w, "Video ID already exists", http.StatusConflict)
		return
	}

	if err != nil {
		writeServiceError(w, r, "Reserve upload", err)
		return
	}
	totalCheckTime := time.Since(start)
	log.Printf("Metadata duplicate check time: %.3f ms", durationMilliseconds(totalCheckTime))

	defer func() {
		if submitted {
			return
		}

		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), metadataTimeout)
		defer cancel()

		if err := s.metadataService.FailUpload(ctx, videoId, revision); err != nil {
			log.Printf("Failed to update upload status: %v", err)
		}
	}()

	uploadDir, err := os.MkdirTemp("", "tritontube-upload-*")
	if err != nil {
		http.Error(w, "Unable to create upload directory", http.StatusInternalServerError)
		return
	}

	defer func() {
		if !submitted {
			if err := os.RemoveAll(uploadDir); err != nil {
				log.Printf("Failed to remove upload directory %s: %v", uploadDir, err)
			}
		}
	}()

	videoPath := filepath.Join(uploadDir, videoId+".mp4")
	dest, err := os.Create(videoPath)
	if err != nil {
		http.Error(w, "Unable to save file", http.StatusInternalServerError)
		return
	}

	start = time.Now()
	_, err = io.Copy(dest, file)
	closeErr := dest.Close()
	if err != nil {
		http.Error(w, "Error saving file", http.StatusInternalServerError)
		return
	}
	totalCopyTime := time.Since(start)
	log.Printf("MP4 file copy time: %.3f ms", durationMilliseconds(totalCopyTime))

	if closeErr != nil {
		http.Error(w, "Error closing uploaded file", http.StatusInternalServerError)
		return
	}

	if r.Context().Err() != nil {
		return
	}

	job := transcodeJob{
		videoID:   videoId,
		revision:  revision,
		uploadDir: uploadDir,
		videoPath: videoPath,
		queuedAt:  time.Now(),
	}

	if !s.jobQueue.submit(job) {
		http.Error(w, "Transcoding queue is closed", http.StatusServiceUnavailable)
		return
	}

	submitted = true

	statusURL := "/jobs/" + url.PathEscape(videoId)

	w.Header().Set("Location", statusURL)
	w.Header().Set("Cache-Control", "no-store")

	if strings.Contains(r.Header.Get("Accept"), "text/html") {
		http.Redirect(w, r, statusURL, http.StatusSeeOther)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusAccepted)
	fmt.Fprintf(w, "Video %s accepted for transcoding\n", videoId)
}

// storeDASHFiles uses a fixed-size worker pool. Each job reads a small group of
// DASH files and sends it through one or more batch gRPC writes. The number of
// goroutines and the in-memory data per job remain bounded for long videos.
func (s *server) storeDASHFiles(ctx context.Context, videoID, dashDir string, entries []os.DirEntry) (int, int, error) {
	regularEntries := make([]os.DirEntry, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			regularEntries = append(regularEntries, entry)
		}
	}

	expectedCount := len(regularEntries)
	if expectedCount == 0 {
		return 0, 0, ctx.Err()
	}

	jobs := make(chan []os.DirEntry)
	workerCount := (expectedCount + uploadBatchSize - 1) / uploadBatchSize
	workerCount = min(workerCount, workerSetting("UPLOAD_WORKERS", uploadWorkerLimit, 256))

	var wg sync.WaitGroup
	var resultMu sync.Mutex
	writtenCount := 0
	var firstErr error

	worker := func() {
		defer wg.Done()
		for batch := range jobs {
			if ctx.Err() != nil {
				return
			}
			files := make([]ContentFile, 0, len(batch))
			for _, entry := range batch {
				filename := entry.Name()
				data, err := os.ReadFile(filepath.Join(dashDir, filename))
				if err != nil {
					resultMu.Lock()
					if firstErr == nil {
						firstErr = fmt.Errorf("read DASH file %s: %w", filename, err)
					}
					resultMu.Unlock()
					files = nil
					break
				}
				files = append(files, ContentFile{VideoID: videoID, Filename: filename, Data: data})
			}
			if len(files) == 0 {
				continue
			}

			if ctx.Err() != nil {
				return
			}
			count, err := s.contentService.WriteBatch(ctx, files)
			resultMu.Lock()
			writtenCount += count
			if err != nil && firstErr == nil {
				firstErr = fmt.Errorf("store DASH batch: %w", err)
			} else if err == nil && count != len(files) && firstErr == nil {
				firstErr = fmt.Errorf("store DASH batch: wrote %d of %d files", count, len(files))
			}
			resultMu.Unlock()
		}
	}

	wg.Add(workerCount)
	for range workerCount {
		go worker()
	}
dispatch:
	for start := 0; start < len(regularEntries); start += uploadBatchSize {
		end := min(start+uploadBatchSize, len(regularEntries))
		select {
		case jobs <- regularEntries[start:end]:
		case <-ctx.Done():
			break dispatch
		}
	}
	close(jobs)
	wg.Wait()

	if firstErr == nil {
		firstErr = ctx.Err()
	}
	return writtenCount, expectedCount, firstErr
}

type JobStatusData struct {
	VideoID  string      `json:"video_id"`
	Status   VideoStatus `json:"status"`
	VideoURL string      `json:"video_url,omitempty"`
}

var jobStatusTemplate = template.Must(template.New("job-status").Parse(jobStatusHTML))

func (s *server) handleJobStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	w.Header().Set("Cache-Control", "no-store")

	videoID := strings.TrimPrefix(r.URL.Path, "/jobs/")

	if videoID == "" || videoID == "." || videoID == ".." || strings.ContainsAny(videoID, `/\`) {
		http.Error(w, "Invalid video ID", http.StatusBadRequest)
		return
	}

	metadata, err := s.metadataService.Read(r.Context(), videoID)
	if err != nil {
		writeServiceError(w, r, "Read job status", err)
		return
	}

	if metadata == nil {
		http.NotFound(w, r)
		return
	}

	data := JobStatusData{
		VideoID: videoID,
		Status:  metadata.Status,
	}

	if isVideoReady(metadata) {
		data.Status = VideoReady
		data.VideoURL = "/videos/" + url.PathEscape(videoID)
	}

	if r.URL.Query().Get("format") == "json" {
		w.Header().Set("Content-Type", "application/json")

		if err := json.NewEncoder(w).Encode(data); err != nil {
			log.Printf("Failed to encode job status: %v", err)
		}
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	if err := jobStatusTemplate.Execute(w, data); err != nil {
		log.Printf("Failed to render job status: %v", err)
	}
}

func isVideoReady(metadata *VideoMetadata) bool {
	return metadata != nil && (metadata.Status == VideoReady || metadata.Status == "")
}

func (s *server) handleVideo(w http.ResponseWriter, r *http.Request) {
	videoId := r.URL.Path[len("/videos/"):]
	log.Println("Video ID:", videoId)

	metadata, err := s.metadataService.Read(r.Context(), videoId)

	if err != nil {
		writeServiceError(w, r, "Read metadata", err)
		return
	}

	if !isVideoReady(metadata) {
		http.NotFound(w, r)
		return
	}

	data := struct {
		Id          string
		ManifestURL string
		UploadedAt  string
	}{
		Id:          metadata.Id,
		ManifestURL: "/content/" + url.PathEscape(videoId) + "/manifest.mpd",
		UploadedAt:  metadata.UploadedAt.Format("2006-01-02 15:04:05"),
	}

	tmpl, err := template.New("video").Parse(videoHTML)
	if err != nil {
		http.Error(w, "Error parsing video template", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)

	if err := tmpl.Execute(w, data); err != nil {
		log.Println("Error rendering video template:", err)
		http.Error(w, "Failed to render video page", http.StatusInternalServerError)
	}
}

func (s *server) handleVideoContent(w http.ResponseWriter, r *http.Request) {
	requestStart := time.Now()
	videoId := "unknown"
	filename := "unknown"
	defer func() {
		if !contentReadLoggingEnabled() {
			return
		}
		log.Printf(
			"Content request total time: video=%s file=%s duration=%.3f ms",
			videoId,
			filename,
			durationMilliseconds(time.Since(requestStart)),
		)
	}()

	videoId = r.URL.Path[len("/content/"):]
	parts := strings.Split(videoId, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		http.Error(w, "Invalid content path", http.StatusBadRequest)
		return
	}
	videoId = parts[0]
	filename = parts[1]
	if contentReadLoggingEnabled() {
		log.Println("Video ID:", videoId, "Filename:", filename)
	}

	metadata, err := s.metadataService.Read(r.Context(), videoId)

	if err != nil {
		writeServiceError(w, r, "Read metadata", err)
		return
	}

	if !isVideoReady(metadata) {
		http.NotFound(w, r)
		return
	}

	content, err := s.contentService.Read(r.Context(), videoId, filename)

	if err != nil {
		writeServiceError(w, r, "Content read", err)
		return
	}
	if len(content) == 0 {
		log.Printf("Storage returned empty content: %s/%s", videoId, filename)
		http.Error(w, "Invalid stored content", http.StatusInternalServerError)
		return
	}

	var contentType string
	switch {
	case strings.HasSuffix(filename, ".mpd"):
		contentType = "application/dash+xml"
	case strings.HasSuffix(filename, ".m4s"), strings.HasSuffix(filename, ".mp4"):
		contentType = "video/mp4"
	default:
		contentType = "application/octet-stream"
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(content)))
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Range")
	w.Header().Set("Accept-Ranges", "bytes")

	start := time.Now()
	if _, err := w.Write(content); err != nil {
		log.Printf("Error writing response: %v", err)
	}
	httpTime := time.Since(start)
	if contentReadLoggingEnabled() {
		log.Printf("HTTP write time: %.3f ms", durationMilliseconds(httpTime))
	}
}

func contentReadLoggingEnabled() bool {
	return os.Getenv("QUIET_CONTENT_READ_LOGS") != "true"
}
