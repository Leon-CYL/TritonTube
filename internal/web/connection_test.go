package web

import (
	"sync"
	"testing"
)

func TestGetConnectionReuse(t *testing.T) {
	service := NewNetworkVideoContentService(nil)

	first, err := service.getConnection("storage1:9001")
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()

	var wg sync.WaitGroup

	for i := 0; i < 100; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()

			conn, err := service.getConnection("storage1:9001")
			if err != nil {
				t.Error(err)
				return
			}

			if conn != first {
				t.Error("duplicate connection created")
			}
		}()
	}

	wg.Wait()

	if len(service.connections) != 1 {
		t.Fatalf("expected 1 connection, got %d", len(service.connections))
	}
}