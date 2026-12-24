package web

import (
	"sync"
	"testing"

	"google.golang.org/grpc/connectivity"
)

func TestGetConnectionReuse(t *testing.T) {
	service := NewNetworkVideoContentService(nil)

	first, err := service.getConnection("storage1:9001")
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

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

func TestPruneConnections(t *testing.T) {
	service := NewNetworkVideoContentService([]string{"node-a:9001"})
	defer service.Close()

	kept, err := service.getConnection("node-a:9001")
	if err != nil {
		t.Fatal(err)
	}

	removed, err := service.getConnection("node-b:9002")
	if err != nil {
		t.Fatal(err)
	}

	service.membershipMu.Lock()
	service.pruneConnections()
	service.membershipMu.Unlock()

	if len(service.connections) != 1 {
		t.Fatalf("expected 1 connection, got %d", len(service.connections))
	}

	if kept.GetState() == connectivity.Shutdown {
		t.Fatal("active node connection was closed")
	}

	if removed.GetState() != connectivity.Shutdown {
		t.Fatal("obsolete connection was not closed")
	}
}

func TestCloseConnections(t *testing.T) {
	service := NewNetworkVideoContentService(nil)

	conn, err := service.getConnection("node-a:9001")
	if err != nil {
		t.Fatal(err)
	}

	if err := service.Close(); err != nil {
		t.Fatal(err)
	}

	if conn.GetState() != connectivity.Shutdown {
		t.Fatal("connection was not closed")
	}

	if _, err := service.getConnection("node-b:9002"); err == nil {
		t.Fatal("created connection after shutdown")
	}

	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
}
