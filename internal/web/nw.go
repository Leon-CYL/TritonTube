package web

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"sync"
	"time"
	"tritontube/internal/proto"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	gproto "google.golang.org/protobuf/proto"
)

const (
	storageDialTimeout  = 3 * time.Second
	storageReadTimeout  = 3 * time.Second
	storageWriteTimeout = 5 * time.Second
	migrationRPCTimeout = 10 * time.Second
	migrationTimeout    = 5 * time.Minute

	storageBatchMaxBytes = 15 * 1024 * 1024
)

// NetworkVideoContentService implements VideoContentService using a network of nodes.
type NetworkVideoContentService struct {
	proto.UnimplementedVideoContentAdminServiceServer
	mu             sync.RWMutex
	membershipSlot chan struct{}
	storageIds     []uint64
	storageServers map[uint64]string
	pendingWrites  map[string][]*proto.FileEntry

	dialStorageNode func(string) (storageRPCClient, func() error, error)
}

type storageRPCClient interface {
	ListFiles(context.Context, *proto.BatchReadRequest, ...grpc.CallOption) (*proto.BatchReadResponse, error)
	ReadFile(context.Context, *proto.ReadRequest, ...grpc.CallOption) (*proto.ReadResponse, error)
	WriteFile(context.Context, *proto.WriteRequest, ...grpc.CallOption) (*proto.WriteResponse, error)
	ReadFiles(context.Context, *proto.BatchReadRequest, ...grpc.CallOption) (*proto.BatchReadResponse, error)
	WriteFiles(context.Context, *proto.BatchWriteRequest, ...grpc.CallOption) (*proto.BatchWriteResponse, error)
	DeleteVideo(context.Context, *proto.DeleteVideoRequest, ...grpc.CallOption) (*proto.DeleteVideoResponse, error)
}

const storageBatchSize = 4

var _ VideoContentService = (*NetworkVideoContentService)(nil)

func NewNetworkVideoContentService(storageServers []string) *NetworkVideoContentService {

	storageIds := make([]uint64, 0, len(storageServers))
	servers := make(map[uint64]string, len(storageServers))
	for _, addr := range storageServers {
		id := HashStringToUint64(addr)
		storageIds = append(storageIds, id)
		servers[id] = addr
	}

	sort.Slice(storageIds, func(i int, j int) bool {
		return storageIds[i] < storageIds[j]
	})

	return &NetworkVideoContentService{
		membershipSlot: make(chan struct{}, 1),
		storageIds:     storageIds,
		storageServers: servers,
		pendingWrites:  make(map[string][]*proto.FileEntry),
	}
}

func configuredMigrationWorkers() int {
	const defaultWorkers = 8
	value, err := strconv.Atoi(os.Getenv("MIGRATION_WORKERS"))
	if err != nil || value < 1 {
		return defaultWorkers
	}
	return value
}

func HashStringToUint64(key string) uint64 {
	sum := sha256.Sum256([]byte(key))
	return binary.BigEndian.Uint64(sum[:8])
}

func (ns *NetworkVideoContentService) FindStorageAddr(str string) string {
	ns.mu.RLock()
	defer ns.mu.RUnlock()

	return findStorageAddr(str, ns.storageIds, ns.storageServers)
}

func (ns *NetworkVideoContentService) Read(ctx context.Context, videoId string, filename string) ([]byte, error) {
	filepath := videoId + "/" + filename

	start := time.Now()
	storageAddr := ns.FindStorageAddr(filepath)
	if storageAddr == "" {
		return nil, status.Error(codes.Unavailable, "no storage node available")
	}
	hashLookupTime := time.Since(start)
	if contentReadLoggingEnabled() {
		log.Printf("Consistent hash lookup time: %.3f ms", durationMilliseconds(hashLookupTime))
	}

	conn, err := grpc.NewClient(
		storageAddr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(proto.MaxMessageSize),
			grpc.MaxCallSendMsgSize(proto.MaxMessageSize),
		),
	)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	client := proto.NewVideoContentStorageServiceClient(conn)

	start = time.Now()
	rpcCtx, cancel := context.WithTimeout(ctx, storageReadTimeout)
	defer cancel()
	response, err := client.ReadFile(rpcCtx, &proto.ReadRequest{
		VideoId:  videoId,
		Filename: filename,
	})
	if err != nil {
		return nil, err
	}
	grpcTime := time.Since(start)
	if contentReadLoggingEnabled() {
		log.Printf("gRPC read file time: %.3f ms", durationMilliseconds(grpcTime))
	}

	return response.Data, nil
}

func (ns *NetworkVideoContentService) Write(ctx context.Context, videoId string, filename string, data []byte) error {
	count, err := ns.WriteBatch(ctx, []ContentFile{{VideoID: videoId, Filename: filename, Data: data}})
	if err == nil && count != 1 {
		return fmt.Errorf("wrote %d of 1 file", count)
	}
	return err
}

func splitStorageBatches(entries []*proto.FileEntry) ([][]*proto.FileEntry, error) {
	return splitBatches(entries, func(entry *proto.FileEntry) (int, error) {
		return gproto.Size(&proto.BatchWriteRequest{Entries: []*proto.FileEntry{entry}}), nil
	})
}

func splitMigrationBatches(entries []*proto.FileEntry) ([][]*proto.FileEntry, error) {
	return splitBatches(entries, migrationEntrySize)
}

// Each repeated message has its own tag and length prefix, so encoded sizes add.
func splitBatches(entries []*proto.FileEntry, encodedSize func(*proto.FileEntry) (int, error)) ([][]*proto.FileEntry, error) {
	var batches [][]*proto.FileEntry
	start, used := 0, 0
	for i, entry := range entries {
		if entry == nil {
			return nil, fmt.Errorf("missing file entry at index %d", i)
		}
		size, err := encodedSize(entry)
		if err != nil {
			return nil, err
		}
		if size > storageBatchMaxBytes {
			return nil, status.Errorf(codes.ResourceExhausted, "file %s/%s exceeds batch size limit", entry.VideoId, entry.Filename)
		}
		if i-start >= storageBatchSize || used+size > storageBatchMaxBytes {
			batches = append(batches, entries[start:i:i])
			start, used = i, 0
		}
		used += size
	}
	if start < len(entries) {
		batches = append(batches, entries[start:])
	}
	return batches, nil
}

// ListFiles supplies size_bytes only. ReadFiles returns data (field 3) instead.
func migrationEntrySize(entry *proto.FileEntry) (int, error) {
	if entry.SizeBytes > uint64(storageBatchMaxBytes) {
		return 0, status.Errorf(codes.ResourceExhausted, "file %s/%s exceeds migration batch limit", entry.VideoId, entry.Filename)
	}
	size := gproto.Size(&proto.FileEntry{VideoId: entry.VideoId, Filename: entry.Filename})
	if entry.SizeBytes > 0 {
		size += protowire.SizeTag(3) + protowire.SizeBytes(int(entry.SizeBytes))
	}
	return protowire.SizeTag(1) + protowire.SizeBytes(size), nil
}

func (ns *NetworkVideoContentService) WriteBatch(ctx context.Context, files []ContentFile) (int, error) {
	grouped := make(map[string][]*proto.FileEntry)
	for _, file := range files {
		key := file.VideoID + "/" + file.Filename
		storageAddr := ns.FindStorageAddr(key)
		if storageAddr == "" {
			return 0, status.Error(codes.Unavailable, "no storage node available")
		}
		grouped[storageAddr] = append(grouped[storageAddr], &proto.FileEntry{
			VideoId: file.VideoID, Filename: file.Filename, Data: file.Data,
		})
	}

	written := 0
	for storageAddr, entries := range grouped {
		batches, err := splitStorageBatches(entries)
		if err != nil {
			return written, err
		}
		client, closeClient, err := ns.dialNode(ctx, storageAddr)
		if err != nil {
			return written, fmt.Errorf("connect to storage node %s: %w", storageAddr, err)
		}
		for _, batch := range batches {
			rpcCtx, cancelRPC := context.WithTimeout(ctx, storageWriteTimeout)
			response, writeErr := client.WriteFiles(rpcCtx, &proto.BatchWriteRequest{Entries: batch})
			cancelRPC()
			if writeErr != nil {
				closeClient()
				return written, fmt.Errorf("batch write to %s: %w", storageAddr, writeErr)
			}
			if response == nil || response.Cnt != uint32(len(batch)) {
				closeClient()
				return written, fmt.Errorf("batch write to %s wrote %d of %d files", storageAddr, response.GetCnt(), len(batch))
			}
			written += int(response.Cnt)
		}
		if err := closeClient(); err != nil {
			return written, err
		}
	}
	return written, nil
}

func (ns *NetworkVideoContentService) DeleteVideo(ctx context.Context, videoID string) error {

	// Prevent membership changes during cleanup.
	select {
	case ns.membershipSlot <- struct{}{}:
		defer func() {
			<-ns.membershipSlot
		}()
	case <-ctx.Done():
		return ctx.Err()
	}

	ns.mu.RLock()

	addresses := make([]string, 0, len(ns.storageServers))

	for _, addr := range ns.storageServers {
		addresses = append(addresses, addr)
	}

	ns.mu.RUnlock()

	var result error

	for _, addr := range addresses {
		client, closeClient, err := ns.dialNode(ctx, addr)

		if err != nil {
			result = errors.Join(result, fmt.Errorf("connect to %s: %w", addr, err))
			continue
		}

		rpcCtx, cancel := context.WithTimeout(ctx, storageWriteTimeout)

		_, err = client.DeleteVideo(
			rpcCtx,
			&proto.DeleteVideoRequest{
				VideoId: videoID,
			},
		)

		cancel()
		closeClient()

		if err != nil {
			result = errors.Join(result, fmt.Errorf("cleanup on %s: %w", addr, err))
		}
	}

	return result
}

// adminError converts local failures at the RPC boundary without changing
// status codes returned by storage nodes.
func adminError(err error) error {
	if err == nil {
		return nil
	}
	if st, ok := status.FromError(err); ok {
		return st.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}
	log.Printf("Admin operation failed: %v", err)
	return status.Error(codes.Internal, "admin operation failed")
}

func (ns *NetworkVideoContentService) AddNode(ctx context.Context, req *proto.AddNodeRequest) (resp *proto.AddNodeResponse, rpcErr error) {
	defer func() { rpcErr = adminError(rpcErr) }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, migrationTimeout)
	defer cancel()
	operationStart := time.Now()
	defer func() {
		log.Printf("AddNode total time: %.3f ms", durationMilliseconds(time.Since(operationStart)))
	}()

	// Serialize membership changes while allowing queued requests to expire.
	select {
	case ns.membershipSlot <- struct{}{}:
		defer func() { <-ns.membershipSlot }()
	case <-ctx.Done():
		return &proto.AddNodeResponse{}, ctx.Err()
	}

	if req.GetNodeAddress() == "" {
		return nil, status.Error(codes.InvalidArgument, "storage node address must not be empty")
	}

	newNodeId := HashStringToUint64(req.NodeAddress)
	ns.mu.RLock()
	_, exists := ns.storageServers[newNodeId]
	currentIDs := append([]uint64(nil), ns.storageIds...)
	currentServers := cloneStorageServers(ns.storageServers)
	ns.mu.RUnlock()

	if exists {
		return nil, status.Errorf(codes.AlreadyExists, "storage node %s already exists", req.NodeAddress)
	}

	start := time.Now()
	peerAddr := findStorageAddr(req.NodeAddress, currentIDs, currentServers)
	peerTime := time.Since(start)
	log.Printf("Peer look up time: %.3f ms\n", durationMilliseconds(peerTime))

	proposedIDs := append([]uint64(nil), currentIDs...)
	proposedIDs = append(proposedIDs, newNodeId)
	sort.Slice(proposedIDs, func(i, j int) bool { return proposedIDs[i] < proposedIDs[j] })

	proposedServers := cloneStorageServers(currentServers)
	proposedServers[newNodeId] = req.NodeAddress

	// Storage processes are managed outside the web service. Verify that the
	// destination is already running before changing membership.
	destClient, closeDestination, err := ns.dialNode(ctx, req.NodeAddress)
	if err != nil {
		return &proto.AddNodeResponse{MigratedFileCount: 0}, fmt.Errorf(
			"connect to destination node %s: %w",
			req.NodeAddress,
			err,
		)
	}
	defer closeDestination()

	// The first node has no existing peer to migrate files from.
	if peerAddr == "" {
		ns.mu.Lock()
		if err := ctx.Err(); err != nil {
			ns.mu.Unlock()
			return &proto.AddNodeResponse{MigratedFileCount: 0}, err
		}

		ns.storageIds = proposedIDs
		ns.storageServers = proposedServers
		ns.mu.Unlock()
		return &proto.AddNodeResponse{MigratedFileCount: 0}, nil
	}

	srcClient, closeSource, err := ns.dialNode(ctx, peerAddr)
	if err != nil {
		return &proto.AddNodeResponse{MigratedFileCount: 0}, fmt.Errorf("connect to source node %s: %w", peerAddr, err)
	}
	defer closeSource()

	start = time.Now()
	rpcCtx, cancelRPC := context.WithTimeout(ctx, migrationRPCTimeout)
	listResponse, err := srcClient.ListFiles(rpcCtx, &proto.BatchReadRequest{})
	cancelRPC()
	if err != nil {
		return &proto.AddNodeResponse{MigratedFileCount: 0}, fmt.Errorf("list files on source node %s: %w", peerAddr, err)
	}
	if listResponse == nil {
		return &proto.AddNodeResponse{MigratedFileCount: 0}, fmt.Errorf("source node %s returned an empty response", peerAddr)
	}
	listFilesTime := time.Since(start)
	log.Printf("AddNode ListFiles time: %.3f ms", durationMilliseconds(listFilesTime))
	log.Printf("Number of files in Node %v: %v\n", peerAddr, len(listResponse.Entries))

	filesToMigrate := make([]*proto.FileEntry, 0)
	for _, entry := range listResponse.Entries {
		filePath := entry.VideoId + "/" + entry.Filename

		target := findStorageAddr(filePath, proposedIDs, proposedServers)
		if target == req.NodeAddress {
			filesToMigrate = append(filesToMigrate, entry)
		}
	}

	count := len(filesToMigrate)
	start = time.Now()

	written, readTime, writeTime, err := migrateFilesBatch(ctx, srcClient, destClient, filesToMigrate)
	log.Printf("AddNode batch ReadFiles time: %.3f ms", durationMilliseconds(readTime))
	log.Printf("AddNode batch WriteFiles time: %.3f ms", durationMilliseconds(writeTime))
	if err != nil {
		return &proto.AddNodeResponse{MigratedFileCount: int32(written)}, err
	}

	if written != len(filesToMigrate) {
		return &proto.AddNodeResponse{
			MigratedFileCount: int32(written),
		}, fmt.Errorf("incomplete migration: wrote %d of %d files", written, len(filesToMigrate))
	}

	end := time.Since(start)

	ns.mu.Lock()
	if err := ctx.Err(); err != nil {
		ns.mu.Unlock()
		return &proto.AddNodeResponse{MigratedFileCount: int32(written)}, err
	}

	ns.storageIds = proposedIDs
	ns.storageServers = proposedServers
	ns.mu.Unlock()
	log.Printf("Added %d files to Node %s\n", count, req.NodeAddress)
	log.Printf("AddNode: Time taken to migrate files: %.3f ms", durationMilliseconds(end))
	if count > 0 {
		log.Printf("AddNode: Average time per file: %.3f ms", durationMilliseconds(end)/float64(count))
	}

	return &proto.AddNodeResponse{MigratedFileCount: int32(count)}, nil
}

func (ns *NetworkVideoContentService) RemoveNode(ctx context.Context, req *proto.RemoveNodeRequest) (resp *proto.RemoveNodeResponse, rpcErr error) {
	defer func() { rpcErr = adminError(rpcErr) }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, migrationTimeout)
	defer cancel()
	operationStart := time.Now()
	defer func() {
		log.Printf("RemoveNode total time: %.3f ms", durationMilliseconds(time.Since(operationStart)))
	}()

	// Serialize membership changes while allowing queued requests to expire.
	select {
	case ns.membershipSlot <- struct{}{}:
		defer func() { <-ns.membershipSlot }()
	case <-ctx.Done():
		return &proto.RemoveNodeResponse{}, ctx.Err()
	}

	if req.GetNodeAddress() == "" {
		return nil, status.Error(codes.InvalidArgument, "storage node address must not be empty")
	}

	ns.mu.RLock()
	currentIDs := append([]uint64(nil), ns.storageIds...)
	currentServers := cloneStorageServers(ns.storageServers)
	ns.mu.RUnlock()

	removeNodeId := HashStringToUint64(req.NodeAddress)
	if _, exists := currentServers[removeNodeId]; !exists {
		return nil, status.Errorf(codes.NotFound, "storage node %s does not exist", req.NodeAddress)
	}
	if len(currentIDs) <= 1 {
		return nil, status.Error(codes.FailedPrecondition, "cannot remove the last storage node")
	}

	proposedIDs := make([]uint64, 0, len(currentIDs)-1)
	for _, id := range currentIDs {
		if id != removeNodeId {
			proposedIDs = append(proposedIDs, id)
		}
	}
	proposedServers := cloneStorageServers(currentServers)
	delete(proposedServers, removeNodeId)

	start := time.Now()
	peerAddr := findStorageAddr(req.NodeAddress, proposedIDs, proposedServers)
	peerTime := time.Since(start)
	log.Printf("Peer look up time: %.3f ms\n", durationMilliseconds(peerTime))

	srcClient, closeSource, err := ns.dialNode(ctx, req.NodeAddress)
	if err != nil {
		return &proto.RemoveNodeResponse{MigratedFileCount: 0}, err
	}
	defer closeSource()

	dstClient, closeDestination, err := ns.dialNode(ctx, peerAddr)
	if err != nil {
		return &proto.RemoveNodeResponse{MigratedFileCount: 0}, err
	}
	defer closeDestination()

	start = time.Now()
	rpcCtx, cancelRPC := context.WithTimeout(ctx, migrationRPCTimeout)
	response, err := srcClient.ListFiles(rpcCtx, &proto.BatchReadRequest{})
	cancelRPC()
	if err != nil {
		log.Printf("ListFiles RPC failed: %v\n", err)
		return &proto.RemoveNodeResponse{MigratedFileCount: 0}, err
	}
	if response == nil {
		return &proto.RemoveNodeResponse{MigratedFileCount: 0}, errors.New("source node returned an empty response")
	}
	listFilesTime := time.Since(start)
	log.Printf("RemoveNode ListFiles time: %.3f ms", durationMilliseconds(listFilesTime))
	log.Printf("Number of files: %v\n", len(response.Entries))

	start = time.Now()
	written, readTime, writeTime, err := migrateFilesBatch(ctx, srcClient, dstClient, response.Entries)

	log.Printf("RemoveNode batch ReadFiles time: %.3f ms", durationMilliseconds(readTime))
	log.Printf("RemoveNode batch WriteFiles time: %.3f ms", durationMilliseconds(writeTime))

	if err != nil {
		return &proto.RemoveNodeResponse{MigratedFileCount: int32(written)}, err
	}

	if written != len(response.Entries) {
		return &proto.RemoveNodeResponse{
			MigratedFileCount: int32(written),
		}, fmt.Errorf("incomplete migration: wrote %d of %d files", written, len(response.Entries))
	}
	end := time.Since(start)

	log.Printf("RemoveNode: Time taken to migrate files: %.3f ms\n", durationMilliseconds(end))
	if len(response.Entries) > 0 {
		log.Printf(
			"RemoveNode: Average time per file: %.3f ms",
			durationMilliseconds(end)/float64(len(response.Entries)),
		)
	}

	ns.mu.Lock()
	if err := ctx.Err(); err != nil {
		ns.mu.Unlock()
		return &proto.RemoveNodeResponse{MigratedFileCount: int32(written)}, err
	}

	ns.storageIds = proposedIDs
	ns.storageServers = proposedServers
	ns.mu.Unlock()

	return &proto.RemoveNodeResponse{MigratedFileCount: int32(len(response.Entries))}, nil
}

func migrateFilesBatch(ctx context.Context, source storageRPCClient, destination storageRPCClient, entries []*proto.FileEntry) (int, time.Duration, time.Duration, error) {
	type migrationBatch struct {
		start    int
		requests []*proto.ReadRequest
	}
	type migrationResult struct {
		written   int
		readTime  time.Duration
		writeTime time.Duration
		err       error
	}

	if err := ctx.Err(); err != nil {
		return 0, 0, 0, err
	}

	workerCount := configuredMigrationWorkers()
	batches, err := splitMigrationBatches(entries)
	if err != nil {
		return 0, 0, 0, err
	}
	batchCount := len(batches)
	workerCount = min(workerCount, batchCount)
	if workerCount == 0 {
		return 0, 0, 0, nil
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan migrationBatch)
	results := make(chan migrationResult, batchCount)
	var workers sync.WaitGroup

	for range workerCount {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for batch := range jobs {
				if ctx.Err() != nil {
					return
				}

				readStart := time.Now()
				rpcCtx, cancelRPC := context.WithTimeout(ctx, migrationRPCTimeout)
				readResponse, err := source.ReadFiles(rpcCtx, &proto.BatchReadRequest{Requests: batch.requests})
				cancelRPC()
				readTime := time.Since(readStart)

				if err != nil {
					results <- migrationResult{readTime: readTime, err: fmt.Errorf("read batch starting at file %d: %w", batch.start, err)}
					cancel()
					return
				}

				if readResponse == nil || len(readResponse.Entries) != len(batch.requests) {
					results <- migrationResult{readTime: readTime, err: fmt.Errorf("read batch starting at file %d returned %d of %d files", batch.start, len(readResponse.GetEntries()), len(batch.requests))}
					cancel()
					return
				}

				if size := gproto.Size(readResponse); size > storageBatchMaxBytes {
					results <- migrationResult{readTime: readTime, err: status.Errorf(codes.ResourceExhausted, "read batch starting at file %d exceeds batch size limit: %d bytes", batch.start, size)}
					cancel()
					return
				}

				if ctx.Err() != nil {
					return
				}

				writeStart := time.Now()
				rpcCtx, cancelRPC = context.WithTimeout(ctx, migrationRPCTimeout)
				writeResponse, err := destination.WriteFiles(rpcCtx, &proto.BatchWriteRequest{Entries: readResponse.Entries})
				cancelRPC()
				writeTime := time.Since(writeStart)

				if err != nil {
					results <- migrationResult{readTime: readTime, writeTime: writeTime, err: fmt.Errorf("write batch starting at file %d: %w", batch.start, err)}
					cancel()
					return
				}

				if writeResponse == nil || writeResponse.Cnt != uint32(len(batch.requests)) {
					results <- migrationResult{readTime: readTime, writeTime: writeTime, err: fmt.Errorf("write batch starting at file %d wrote %d of %d files", batch.start, writeResponse.GetCnt(), len(batch.requests))}
					cancel()
					return
				}
				results <- migrationResult{written: int(writeResponse.Cnt), readTime: readTime, writeTime: writeTime}
			}
		}()
	}

	go func() {
		defer close(jobs)
		start := 0
		for _, batch := range batches {
			requests := make([]*proto.ReadRequest, 0, len(batch))
			for _, entry := range batch {
				requests = append(requests, &proto.ReadRequest{VideoId: entry.VideoId, Filename: entry.Filename})
			}

			select {
			case jobs <- migrationBatch{start: start, requests: requests}:
				start += len(batch)
			case <-ctx.Done():
				return
			}
		}
	}()

	go func() {
		workers.Wait()
		close(results)
	}()

	var written int
	var totalReadTime, totalWriteTime time.Duration
	var firstErr error
	for result := range results {
		written += result.written
		totalReadTime += result.readTime
		totalWriteTime += result.writeTime
		if firstErr == nil && result.err != nil {
			firstErr = result.err
		}
	}

	if firstErr == nil {
		firstErr = ctx.Err()
	}

	if firstErr == nil && written != len(entries) {
		firstErr = fmt.Errorf("incomplete migration: wrote %d of %d files", written, len(entries))
	}

	return written, totalReadTime, totalWriteTime, firstErr
}

func findStorageAddr(key string, storageIDs []uint64, storageServers map[uint64]string) string {
	if len(storageIDs) == 0 {
		return ""
	}

	objectID := HashStringToUint64(key)
	for _, id := range storageIDs {
		if objectID <= id {
			return storageServers[id]
		}
	}
	return storageServers[storageIDs[0]]
}

func cloneStorageServers(source map[uint64]string) map[uint64]string {
	result := make(map[uint64]string, len(source)+1)
	for id, address := range source {
		result[id] = address
	}
	return result
}

func (ns *NetworkVideoContentService) dialNode(ctx context.Context, address string) (storageRPCClient, func() error, error) {
	dialCtx, cancel := context.WithTimeout(ctx, storageDialTimeout)
	defer cancel()
	if err := dialCtx.Err(); err != nil {
		return nil, nil, err
	}
	if ns.dialStorageNode != nil {
		return ns.dialStorageNode(address)
	}

	conn, err := grpc.NewClient(
		address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(proto.MaxMessageSize),
			grpc.MaxCallSendMsgSize(proto.MaxMessageSize),
		),
	)
	if err != nil {
		return nil, nil, err
	}
	conn.Connect()
	for state := conn.GetState(); state != connectivity.Ready; state = conn.GetState() {
		if state == connectivity.TransientFailure {
			conn.Close()
			return nil, nil, status.Error(codes.Unavailable, "storage node unavailable")
		}
		if !conn.WaitForStateChange(dialCtx, state) {
			conn.Close()
			return nil, nil, dialCtx.Err()
		}
	}
	return proto.NewVideoContentStorageServiceClient(conn), conn.Close, nil
}

func (ns *NetworkVideoContentService) ListNodes(ctx context.Context, req *proto.ListNodesRequest) (*proto.ListNodesResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, status.FromContextError(err).Err()
	}
	ns.mu.RLock()
	defer ns.mu.RUnlock()

	nodes := make([]string, 0, len(ns.storageIds))

	for _, id := range ns.storageIds {
		nodes = append(nodes, ns.storageServers[id])
	}

	return &proto.ListNodesResponse{Nodes: nodes}, nil
}
