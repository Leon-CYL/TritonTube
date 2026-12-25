package web

import "testing"

func TestTranscodeQueueCapacity(t *testing.T) {
	q := newTranscodeQueue(2)

	if !q.tryReserve() {
		t.Fatal("expected first reservation to succeed")
	}
	q.submit(transcodeJob{videoID: "video1"})

	if !q.tryReserve() {
		t.Fatal("expected second reservation to succeed")
	}
	q.submit(transcodeJob{videoID: "video2"})

	if q.tryReserve() {
		t.Fatal("expected full queue to reject reservation")
	}

	job, ok := q.next()
	if !ok || job.videoID != "video1" {
		t.Fatal("expected first job in FIFO order")
	}

	if !q.tryReserve() {
		t.Fatal("expected available queue capacity")
	}

	q.release()
}
