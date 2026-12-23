package shutdown

import (
	"log"
	"time"

	"google.golang.org/grpc"
)

func StopGRPC(server *grpc.Server, timeout time.Duration) {
	done := make(chan struct{})

	go func() {
		server.GracefulStop()
		close(done)
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-done:
		log.Println("gRPC server stopped gracefully")
	case <-timer.C:
		log.Println("gRPC shutdown timed out, forcing stop")
		server.Stop()
	}
}
