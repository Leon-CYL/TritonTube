package web

import "time"

const transcodeQueueCapacity = 4

type transcodeJob struct {
	videoID   string
	revision  int64
	uploadDir string
	videoPath string
	queuedAt  time.Time
}

type transcodeQueue struct {
	jobs  chan transcodeJob
	slots chan struct{}
}

func newTranscodeQueue(capacity int) *transcodeQueue {
	return &transcodeQueue{
		jobs:  make(chan transcodeJob, capacity),
		slots: make(chan struct{}, capacity),
	}
}

func (q *transcodeQueue) tryReserve() bool {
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

func (q *transcodeQueue) submit(job transcodeJob) {
	q.jobs <- job
}

func (q *transcodeQueue) next() (transcodeJob, bool) {
	job, ok := <-q.jobs
	if ok {
		q.release()
	}
	return job, ok
}
