package web

import "testing"

func TestWorkerSettings(t *testing.T) {
	for _, v := range []string{"", "0", "-1", "invalid", "1025"} {
		t.Setenv("TRANSCODE_QUEUE_CAPACITY", v)
		if got := cap(NewServer(nil, nil).jobQueue.jobs); got != transcodeQueueCapacity {
			t.Fatalf("capacity %q: %d", v, got)
		}
	}
	t.Setenv("TRANSCODE_QUEUE_CAPACITY", "2")
	q := NewServer(nil, nil).jobQueue
	if cap(q.jobs) != 2 || cap(q.slots) != 2 {
		t.Fatal("queue capacity not applied")
	}
}
