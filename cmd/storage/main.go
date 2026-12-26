package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"
	"tritontube/internal/proto"
	"tritontube/internal/shutdown"
	"tritontube/internal/storage"

	"google.golang.org/grpc"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "storage:", err)
		os.Exit(1)
	}
}

func run() error {
	host := flag.String("host", "localhost", "Host address for the server")
	port := flag.Int("port", 8090, "Port number for the server")
	metricsPort := flag.Int("metrics-port", 9091, "Prometheus metrics port (0 disables metrics)")
	flag.Parse()

	if *metricsPort < 0 || *metricsPort > 65535 {
		return errors.New("invalid metrics port")
	}

	if *port <= 0 {
		return errors.New("port number must be positive")
	}
	if flag.NArg() < 1 {
		return errors.New("usage: storage [OPTIONS] <baseDir>: base directory is required")
	}
	baseDir := flag.Arg(0)

	fmt.Println("Starting storage server...")
	fmt.Printf("Host: %s\n", *host)
	fmt.Printf("Port: %d\n", *port)
	fmt.Printf("Base Directory: %s\n", baseDir)

	grpcServer := grpc.NewServer(
		grpc.MaxRecvMsgSize(proto.MaxMessageSize),
		grpc.MaxSendMsgSize(proto.MaxMessageSize),
	)

	server := storage.NewStorageServer(baseDir)

	if server == nil {
		return errors.New("storage server initialization failed")
	}

	proto.RegisterVideoContentStorageServiceServer(grpcServer, server)

	lis, err := net.Listen("tcp", net.JoinHostPort(*host, strconv.Itoa(*port)))
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	defer lis.Close()

	if *metricsPort != 0 {
		metricsAddr := net.JoinHostPort(*host, strconv.Itoa(*metricsPort))

		stopMetrics, err := server.StartMetrics(metricsAddr)
		if err != nil {
			return fmt.Errorf("start metrics server: %w", err)
		}

		defer stopMetrics()
	}

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	serveErr := make(chan error, 1)
	go func() { serveErr <- grpcServer.Serve(lis) }()
	fmt.Printf("Storage server %s is running...\n", lis.Addr())

	select {
	case <-signalCtx.Done():
		fmt.Println("Stopping storage server...")
	case err = <-serveErr:
	}
	stopSignals()
	shutdown.StopGRPC(grpcServer, 30*time.Second)

	if err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("serve gRPC: %w", err)
	}
	return nil
}
