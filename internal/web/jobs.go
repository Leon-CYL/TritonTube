package web

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const transcodeQueueCapacity = 4
const transcodeJobTimeout = 15 * time.Minute

type transcodeJob struct {
	videoID   string
	revision  int64
	uploadDir string
	videoPath string
	queuedAt  time.Time
}

type transcodeQueue struct {
	jobs   chan transcodeJob
	slots  chan struct{}
	mu     sync.Mutex
	closed bool
}

func newTranscodeQueue(capacity int) *transcodeQueue {
	return &transcodeQueue{
		jobs:  make(chan transcodeJob, capacity),
		slots: make(chan struct{}, capacity),
	}
}

func (q *transcodeQueue) tryReserve() bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return false
	}

	select {
	case q.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (q *transcodeQueue) release() {
	<-q.slots
}

func (q *transcodeQueue) submit(job transcodeJob) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	if q.closed {
		return false
	}

	q.jobs <- job
	return true
}

func (q *transcodeQueue) next() (transcodeJob, bool) {
	job, ok := <-q.jobs
	if ok {
		q.release()
	}
	return job, ok
}

func (q *transcodeQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()

	if !q.closed {
		q.closed = true
		close(q.jobs)
	}
}

// StartTranscodeWorkers starts the pool once before serving HTTP requests.
func (s *server) StartTranscodeWorkers() {
	ctx, cancel := context.WithCancel(context.Background())
	s.workerCancel = cancel
	s.workerDone = make(chan struct{})

	var wg sync.WaitGroup
	workers := workerSetting("TRANSCODE_WORKERS", maxConcurrentFFmpeg, 64)
	wg.Add(workers)

	for i := 0; i < workers; i++ {
		go func(workerID int) {
			defer wg.Done()

			for {
				job, ok := s.jobQueue.next()
				if !ok {
					return
				}

				jobCtx, cancelJob := context.WithTimeout(ctx, transcodeJobTimeout)

				wait := time.Since(job.queuedAt)
				transcodeQueueWait.Observe(wait.Seconds())
				log.Printf("Worker %d processing video %s", workerID, job.videoID)
				log.Printf("Job queue wait time: %.3f ms", durationMilliseconds(wait))

				activeTranscodeWorkers.Inc()
				err := s.processTranscodeJob(jobCtx, job)
				activeTranscodeWorkers.Dec()
				if err != nil {
					transcodeJobs.WithLabelValues("failed").Inc()
					log.Printf("Transcoding job %s failed: %v", job.videoID, err)
				} else {
					transcodeJobs.WithLabelValues("success").Inc()
				}
				cancelJob()
			}
		}(i)
	}

	go func() {
		wg.Wait()
		close(s.workerDone)
	}()
}

func (s *server) processTranscodeJob(ctx context.Context, job transcodeJob) error {
	completed := false
	storageAttempted := false

	defer func() {
		if err := os.RemoveAll(job.uploadDir); err != nil {
			log.Printf("Failed to remove upload directory %s: %v", job.uploadDir, err)
		}
	}()

	defer func() {
		if completed {
			return
		}

		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), metadataTimeout)
		err := s.metadataService.FailUpload(cleanupCtx, job.videoID, job.revision)
		cancel()

		if err != nil {
			log.Printf("Failed to update upload status: %v", err)
			return
		}

		// Delete replicas only after the failed reservation is confirmed.
		if storageAttempted {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()

			if err := s.contentService.DeleteVideo(cleanupCtx, job.videoID); err != nil {
				log.Printf("Cleanup incomplete for video %s: %v", job.videoID, err)
			}
		}
	}()

	if err := ctx.Err(); err != nil {
		return err
	}

	dashDir := filepath.Join(job.uploadDir, "dash")
	if err := os.MkdirAll(dashDir, 0755); err != nil {
		return err
	}

	manifestPath := filepath.Join(dashDir, "manifest.mpd")

	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-i", job.videoPath,
		"-c:v", "libx264",
		"-preset", "veryfast",
		"-threads", strconv.Itoa(workerSetting("FFMPEG_THREADS", 2, 64)),
		"-c:a", "aac",
		"-bf", "1",
		"-keyint_min", "120",
		"-g", "120",
		"-sc_threshold", "0",
		"-b:v", "3000k",
		"-b:a", "128k",
		"-f", "dash",
		"-use_timeline", "1",
		"-use_template", "1",
		"-init_seg_name", "init-$RepresentationID$.m4s",
		"-media_seg_name", "chunk-$RepresentationID$-$Number%05d$.m4s",
		"-seg_duration", "4",
		manifestPath,
	)

	start := time.Now()
	output, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	transcodeDuration.Observe(elapsed.Seconds())
	log.Printf("FFmpeg transcoding time: %.3f ms", durationMilliseconds(elapsed))

	if err != nil {
		return fmt.Errorf("ffmpeg failed: %w: %s", err, output)
	}

	entries, err := os.ReadDir(dashDir)
	if err != nil {
		return err
	}

	storageAttempted = true

	start = time.Now()
	fileCount, expectedCount, err := s.storeDASHFiles(ctx, job.videoID, dashDir, entries)

	if err != nil {
		return err
	}

	if expectedCount == 0 || fileCount != expectedCount {
		return fmt.Errorf("stored %d of %d DASH files", fileCount, expectedCount)
	}

	log.Printf("DASH storage time: video=%s files=%d duration=%.3f ms", job.videoID, fileCount, durationMilliseconds(time.Since(start)))

	if err := s.metadataService.CompleteUpload(ctx, job.videoID, job.revision); err != nil {
		return err
	}

	completed = true

	log.Printf("Video %s is ready", job.videoID)
	return nil
}

func (s *server) StopTranscodeWorkers(ctx context.Context) error {
	s.jobQueue.close()
	defer s.workerCancel()

	select {
	case <-s.workerDone:
		return nil

	case <-ctx.Done():
		s.workerCancel()
		<-s.workerDone
		return ctx.Err()
	}
}
