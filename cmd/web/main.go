package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"tritontube/internal/proto"
	"tritontube/internal/shutdown"
	"tritontube/internal/web"

	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
)

// printUsage prints the usage information for the application
func printUsage() {
	fmt.Println("Usage: ./program [OPTIONS] METADATA_TYPE METADATA_OPTIONS CONTENT_TYPE CONTENT_OPTIONS")
	fmt.Println()
	fmt.Println("Arguments:")
	fmt.Println("  METADATA_TYPE         Metadata service type (etcd)")
	fmt.Println("  METADATA_OPTIONS      Options for metadata service (e.g., db path)")
	fmt.Println("  CONTENT_TYPE          Content service type (fs, nw)")
	fmt.Println("  CONTENT_OPTIONS       Options for content service (e.g., base dir, network addresses)")
	fmt.Println()
	fmt.Println("Options:")
	flag.PrintDefaults()
	fmt.Println()
	fmt.Println("Example: ./program etcd db.db fs /path/to/videos")
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "web:", err)
		os.Exit(1)
	}
}

func run() error {
	port := flag.Int("port", 8080, "Port number for the web server")
	host := flag.String("host", "localhost", "Host address for the web server")

	flag.Usage = printUsage

	flag.Parse()

	if len(flag.Args()) != 4 {
		return errors.New("incorrect number of arguments; expected metadata and content configuration")
	}

	metadataServiceType := flag.Arg(0)
	metadataServiceOptions := flag.Arg(1)
	contentServiceType := flag.Arg(2)
	contentServiceOptions := flag.Arg(3)

	if *port <= 0 {
		return fmt.Errorf("invalid port number: %d", *port)
	}
	var err error

	var metadataService web.VideoMetadataService
	fmt.Println("Creating metadata service of type", metadataServiceType, "with options", metadataServiceOptions)
	switch metadataServiceType {
	case "etcd":
		nodes := strings.Split(metadataServiceOptions, ",")
		etcdService, createErr := web.NewEtcdVideoMetadataService(nodes)

		if createErr != nil {
			return fmt.Errorf("create metadata service: %w", createErr)
		}
		defer etcdService.Close()
		metadataService = etcdService

	default:
		return fmt.Errorf("unknown metadata service type %q; supported: etcd", metadataServiceType)
	}

	var contentService web.VideoContentService
	var grpcServer *grpc.Server
	var adminLis net.Listener
	serveErrs := make(chan error, 2)
	fmt.Println("Creating content service of type", contentServiceType, "with options", contentServiceOptions)
	switch contentServiceType {
	case "nw":
		nodes := strings.Split(contentServiceOptions, ",")

		if len(nodes) < 2 {
			return errors.New("content options require one admin address and at least one storage node")
		}

		etcdService, ok := metadataService.(*web.EtcdVideoMetadataService)
		if !ok {
			return fmt.Errorf("network storage requires etcd")
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		addresses, err := etcdService.LoadOrInitMembership(ctx, nodes[1:])
		cancel()

		if err != nil {
			return fmt.Errorf("initialize cluster membership: %w", err)
		}

		networkService := web.NewNetworkVideoContentService(addresses)
		networkService.SetMembershipStore(etcdService)

		defer func() {
			if err := networkService.Close(); err != nil {
				log.Printf("Failed to close storage connections: %v", err)
			}
		}()

		grpcServer = grpc.NewServer()
		proto.RegisterVideoContentAdminServiceServer(grpcServer, networkService)

		adminLis, err = net.Listen("tcp", nodes[0])
		if err != nil {
			return fmt.Errorf("listen for admin gRPC on %s: %w", nodes[0], err)
		}
		defer adminLis.Close()

		contentService = networkService
		if os.Getenv("REDIS_CACHE_ENABLED") != "false" {
			redisAddr := os.Getenv("REDIS_ADDR")
			if redisAddr == "" {
				redisAddr = "localhost:6379"
			}
			redisClient := redis.NewClient(&redis.Options{Addr: redisAddr, ContextTimeoutEnabled: true, MaxRetries: -1, DialerRetries: 1})
			defer redisClient.Close()

			contentService = web.NewCachedContentService(
				networkService,
				redisClient,
				10*time.Minute,
			)
		}

	default:
		return fmt.Errorf("unknown content service type %q; supported: nw", contentServiceType)
	}

	server := web.NewServer(metadataService, contentService)
	server.RegisterMetrics()
	listenAddr := fmt.Sprintf("%s:%d", *host, *port)
	lis, err := net.Listen("tcp", listenAddr)
	if err != nil {
		return fmt.Errorf("listen for HTTP on %s: %w", listenAddr, err)
	}
	defer lis.Close()
	server.StartTranscodeWorkers()

	signalCtx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignals()

	go func() { serveErrs <- grpcServer.Serve(adminLis) }()
	go func() { serveErrs <- server.Start(lis) }()
	fmt.Printf("Admin server %s is running...\n", adminLis.Addr())
	fmt.Printf("Starting web server on %s\n", listenAddr)

	var serveErr error
	select {
	case <-signalCtx.Done():
		fmt.Println("Stopping web and admin servers...")
	case serveErr = <-serveErrs:
	}
	stopSignals()

	grpcDone := make(chan struct{})
	go func() {
		defer close(grpcDone)
		shutdown.StopGRPC(grpcServer, 30*time.Second)
	}()

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("HTTP shutdown failed: %v", err)
		if err := server.ForceClose(); err != nil {
			log.Printf("HTTP force close failed: %v", err)
		}
	}

	// Failed uploads may still need storage and metadata after a forced close.
	cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 40*time.Second)

	if err := server.WaitForHandlers(cleanupCtx); err != nil {
		log.Printf("Request cleanup timed out: %v", err)
		if err := server.ForceClose(); err != nil {
			log.Printf("HTTP force close failed: %v", err)
		}
		// Keep dependencies alive until every handler has released its reservation.
		server.WaitForHandlers(context.Background())
	}
	cleanupCancel()

	workerCtx, workerCancel := context.WithTimeout(context.Background(), 3*time.Minute)

	if err := server.StopTranscodeWorkers(workerCtx); err != nil {
		log.Printf("Transcoding worker shutdown: %v", err)
	}

	workerCancel()

	<-grpcDone

	if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) && !errors.Is(serveErr, grpc.ErrServerStopped) {
		return serveErr
	}
	return nil
}
