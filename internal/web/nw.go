package web

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"
	"sync"
	"time"
	"tritontube/internal/proto"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	gproto "google.golang.org/protobuf/proto"
)

const (
	storageDialTimeout  = 3 * time.Second
	replicaCooldown     = 5 * time.Second
	storageReadTimeout  = 3 * time.Second
	storageWriteTimeout = 5 * time.Second
	migrationRPCTimeout = 10 * time.Second
	migrationTimeout    = 5 * time.Minute

	storageBatchMaxBytes = 15 * 1024 * 1024
)

// NetworkVideoContentService implements VideoContentService using a network of nodes.
type NetworkVideoContentService struct {
	proto.UnimplementedVideoContentAdminServiceServer
	mu                  sync.RWMutex
	membershipMu        sync.RWMutex
	membershipStore     MembershipStore
	membershipUncertain bool
	ring                []virtualNode
	storageServers      map[string]struct{}
	cooldownMu          sync.Mutex
	unavailableUntil    map[string]time.Time
	connMu              sync.Mutex
	connections         map[string]*grpc.ClientConn
	connectionsClosed   bool

	dialStorageNode func(string) (storageRPCClient, func() error, error)
}

// SetMembershipStore must be called before serving requests.
func (ns *NetworkVideoContentService) SetMembershipStore(store MembershipStore) {
	ns.membershipStore = store
}

type storageRPCClient interface {
	ListFiles(context.Context, *proto.BatchReadRequest, ...grpc.CallOption) (*proto.BatchReadResponse, error)
	ReadFile(context.Context, *proto.ReadRequest, ...grpc.CallOption) (*proto.ReadResponse, error)
	WriteFile(context.Context, *proto.WriteRequest, ...grpc.CallOption) (*proto.WriteResponse, error)
	ReadFiles(context.Context, *proto.BatchReadRequest, ...grpc.CallOption) (*proto.BatchReadResponse, error)
	WriteFiles(context.Context, *proto.BatchWriteRequest, ...grpc.CallOption) (*proto.BatchWriteResponse, error)
	DeleteVideo(context.Context, *proto.DeleteVideoRequest, ...grpc.CallOption) (*proto.DeleteVideoResponse, error)
	DeleteFiles(context.Context, *proto.DeleteFilesRequest, ...grpc.CallOption) (*proto.DeleteFilesResponse, error)
}

const storageBatchSize = 4

var _ VideoContentService = (*NetworkVideoContentService)(nil)

func NewNetworkVideoContentService(storageServers []string) *NetworkVideoContentService {
	servers := make(map[string]struct{}, len(storageServers))

	for _, addr := range storageServers {
		servers[addr] = struct{}{}
	}

	return &NetworkVideoContentService{
		ring:           buildHashRing(servers),
		storageServers: servers,
		connections:    make(map[string]*grpc.ClientConn),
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

func (ns *NetworkVideoContentService) FindStorageAddr(key string) string {
	ns.mu.RLock()
	defer ns.mu.RUnlock()

	return findVirtualStorageAddr(key, ns.ring)
}

func (ns *NetworkVideoContentService) FindReplicas(key string) ([]string, error) {
	ns.mu.RLock()
	defer ns.mu.RUnlock()

	replicas, err := findReplicaAddrs(key, ns.ring)
	if err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}

	return replicas, nil
}

func (ns *NetworkVideoContentService) readReplica(ctx context.Context, addr, videoID, filename string) ([]byte, error) {
	rpcCtx, cancel := context.WithTimeout(ctx, storageReadTimeout)
	defer cancel()

	client, closeClient, err := ns.dialNode(rpcCtx, addr)
	if err != nil {
		return nil, err
	}
	defer closeClient()

	response, err := client.ReadFile(rpcCtx, &proto.ReadRequest{VideoId: videoID, Filename: filename})
	if err != nil {
		return nil, err
	}

	return response.Data, nil
}

// Prefer responsive replicas, retaining every assigned copy as a last resort.
// Preserve ring order within each group, including when every node is cooling.
func (ns *NetworkVideoContentService) readOrder(replicas []string, now time.Time) []string {
	ns.cooldownMu.Lock()
	defer ns.cooldownMu.Unlock()
	if len(ns.unavailableUntil) == 0 {
		return replicas
	}
	order := make([]string, 0, len(replicas))
	for _, addr := range replicas {
		if !now.Before(ns.unavailableUntil[addr]) {
			delete(ns.unavailableUntil, addr)
			order = append(order, addr)
		}
	}
	for _, addr := range replicas {
		if _, cooling := ns.unavailableUntil[addr]; cooling {
			order = append(order, addr)
		}
	}
	return order
}

func (ns *NetworkVideoContentService) Read(ctx context.Context, videoId string, filename string) ([]byte, error) {
	ns.membershipMu.RLock()
	defer ns.membershipMu.RUnlock()

	if ns.membershipUncertain {
		return nil, status.Error(codes.Unavailable, "cluster membership uncertain")
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	key := videoId + "/" + filename

	start := time.Now()
	replicas, err := ns.FindReplicas(key)
	if err != nil {
		return nil, err
	}

	if contentReadLoggingEnabled() {
		log.Printf("Replica lookup time: %.3f ms", durationMilliseconds(time.Since(start)))
	}

	start = time.Now()

	var corrupted, unavailable bool

	for _, addr := range ns.readOrder(replicas, time.Now()) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		data, err := ns.readReplica(ctx, addr, videoId, filename)

		if ctx.Err() != nil {
			return nil, ctx.Err()
		}

		if err == nil {
			if addr != replicas[0] {
				replicaFailovers.Inc()
			}

			if contentReadLoggingEnabled() {
				log.Printf("gRPC read file time: %.3f ms", durationMilliseconds(time.Since(start)))

				if addr != replicas[0] {
					log.Printf("Replica failover succeeded: %s", addr)
				}
			}

			return data, nil
		}

		if contentReadLoggingEnabled() {
			log.Printf("Replica %s read failed: %v", addr, err)
		}

		code := status.Code(err)
		replicaReadFailures.WithLabelValues(code.String()).Inc()
		if code == codes.Unavailable || code == codes.DeadlineExceeded || errors.Is(err, context.DeadlineExceeded) {
			ns.cooldownMu.Lock()
			if ns.unavailableUntil == nil {
				ns.unavailableUntil = make(map[string]time.Time)
			}
			ns.unavailableUntil[addr] = time.Now().Add(replicaCooldown)
			ns.cooldownMu.Unlock()
		}

		switch status.Code(err) {
		case codes.DataLoss:
			corrupted = true

		case codes.NotFound:
			// Try the next replica.

		case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled,
			codes.Internal, codes.Unknown, codes.ResourceExhausted:
			unavailable = true

		default:
			return nil, err
		}
	}

	if corrupted {
		return nil, status.Error(codes.DataLoss, "corrupted replica detected and no healthy copy found")
	}

	if unavailable {
		return nil, status.Error(codes.Unavailable, "no healthy replica available")
	}

	return nil, status.Error(codes.NotFound, "file not found on any replica")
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

func (ns *NetworkVideoContentService) writeStorageBatch(ctx context.Context, addr string, entries []*proto.FileEntry) error {
	rpcCtx, cancel := context.WithTimeout(ctx, storageWriteTimeout)
	defer cancel()

	client, closeClient, err := ns.dialNode(rpcCtx, addr)
	if err != nil {
		return err
	}
	defer closeClient()

	response, err := client.WriteFiles(rpcCtx, &proto.BatchWriteRequest{Entries: entries})
	if err != nil {
		return err
	}

	if int(response.Cnt) != len(entries) {
		return status.Errorf(codes.Internal, "node %s wrote %d of %d files", addr, response.Cnt, len(entries))
	}

	return nil
}

func (ns *NetworkVideoContentService) WriteBatch(ctx context.Context, files []ContentFile) (int, error) {
	ns.membershipMu.RLock()
	defer ns.membershipMu.RUnlock()

	if ns.membershipUncertain {
		return 0, status.Error(codes.Unavailable, "cluster membership uncertain")
	}

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	grouped := make(map[string][]*proto.FileEntry)

	for _, file := range files {
		key := file.VideoID + "/" + file.Filename
		replicas, err := ns.FindReplicas(key)
		if err != nil {
			return 0, err
		}

		entry := &proto.FileEntry{
			VideoId: file.VideoID, Filename: file.Filename, Data: file.Data,
		}

		for _, addr := range replicas {
			grouped[addr] = append(grouped[addr], entry)
		}
	}

	// Validate and prepare all batches before starting writes.
	prepared := make(map[string][][]*proto.FileEntry, len(grouped))

	for addr, entries := range grouped {
		batches, err := splitStorageBatches(entries)
		if err != nil {
			return 0, err
		}

		prepared[addr] = batches
	}

	// Start one worker per physical storage node.
	var wg sync.WaitGroup
	results := make(chan error, len(prepared))

	for addr, batches := range prepared {
		wg.Add(1)

		go func(addr string, batches [][]*proto.FileEntry) {
			defer wg.Done()

			for _, batch := range batches {
				if err := ns.writeStorageBatch(ctx, addr, batch); err != nil {
					results <- fmt.Errorf("write to %s: %w", addr, err)
					return
				}
			}

			results <- nil
		}(addr, batches)
	}

	// Wait for every destination to finish.
	wg.Wait()
	close(results)

	var writeErr error

	for err := range results {
		if err != nil {
			writeErr = errors.Join(writeErr, err)
		}
	}

	if writeErr != nil {
		return 0, writeErr
	}

	return len(files), nil
}

func (ns *NetworkVideoContentService) DeleteVideo(ctx context.Context, videoID string) error {
	ns.membershipMu.RLock()
	defer ns.membershipMu.RUnlock()
	if ns.membershipUncertain {
		return status.Error(codes.Unavailable, "cluster membership uncertain")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	ns.mu.RLock()

	addresses := make([]string, 0, len(ns.storageServers))

	for addr := range ns.storageServers {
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
		_, err = client.DeleteVideo(rpcCtx, &proto.DeleteVideoRequest{VideoId: videoID})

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

func (ns *NetworkVideoContentService) AddNode(ctx context.Context, req *proto.AddNodeRequest) (*proto.AddNodeResponse, error) {
	count, err := ns.changeMembership(ctx, req.GetNodeAddress(), true)
	return &proto.AddNodeResponse{MigratedFileCount: int32(count)}, adminError(err)
}

func (ns *NetworkVideoContentService) RemoveNode(ctx context.Context, req *proto.RemoveNodeRequest) (*proto.RemoveNodeResponse, error) {
	count, err := ns.changeMembership(ctx, req.GetNodeAddress(), false)
	return &proto.RemoveNodeResponse{MigratedFileCount: int32(count)}, adminError(err)
}

func (ns *NetworkVideoContentService) changeMembership(ctx context.Context, addr string, adding bool) (int, error) {
	ns.membershipMu.Lock()
	defer ns.membershipMu.Unlock()
	defer ns.pruneConnections()

	if ns.membershipUncertain {
		return 0, status.Error(codes.Unavailable, "cluster membership uncertain")
	}

	ctx, cancel := context.WithTimeout(ctx, migrationTimeout)
	defer cancel()
	operation := "RemoveNode"
	if adding {
		operation = "AddNode"
	}
	start := time.Now()
	defer func() { log.Printf("%s total time: %.3f ms", operation, durationMilliseconds(time.Since(start))) }()

	if err := ctx.Err(); err != nil {
		return 0, err
	}

	if addr == "" {
		return 0, status.Error(codes.InvalidArgument, "storage address must not be empty")
	}

	// Published rings and membership maps are immutable.
	ns.mu.RLock()
	currentRing, currentServers := ns.ring, ns.storageServers
	ns.mu.RUnlock()
	_, exists := currentServers[addr]
	proposedServers := cloneStorageServers(currentServers)

	if adding {
		if exists {
			return 0, status.Errorf(codes.AlreadyExists, "storage node %s already exists", addr)
		}
		_, closeClient, err := ns.dialNode(ctx, addr)
		if err != nil {
			return 0, err
		}
		closeClient()
		proposedServers[addr] = struct{}{}
	} else {
		if !exists {
			return 0, status.Errorf(codes.NotFound, "storage node %s does not exist", addr)
		}

		if len(currentServers)-1 < replicationFactor {
			return 0, status.Errorf(codes.FailedPrecondition, "at least %d storage nodes must remain", replicationFactor)
		}

		delete(proposedServers, addr)
	}

	proposedRing := buildHashRing(proposedServers)
	obsolete := make(map[string][]*proto.ReadRequest)
	total, err := ns.migrateReplicas(ctx, currentServers, currentRing, proposedRing, obsolete)
	if err != nil {
		return total, err
	}

	if err := ctx.Err(); err != nil {
		return total, err
	}
	// Once durable, the new ring must be published even if the caller disconnects.
	if ns.membershipStore != nil {
		current := membershipAddresses(currentServers)
		proposed := membershipAddresses(proposedServers)
		if err := ns.membershipStore.SaveMembership(context.WithoutCancel(ctx), current, proposed); err != nil {
			ns.membershipUncertain = true
			log.Printf("Membership persistence failed: %v", err)
			return total, status.Error(codes.Unavailable, "membership could not be confirmed; restart required")
		}
	}
	ns.mu.Lock()
	ns.ring, ns.storageServers = proposedRing, proposedServers
	ns.mu.Unlock()
	if !adding {
		ns.cooldownMu.Lock()
		delete(ns.unavailableUntil, addr)
		ns.cooldownMu.Unlock()
	}

	if ns.membershipStore != nil {
		cleanupCtx, cancelCleanup := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancelCleanup()
		if err := ns.cleanupObsoleteFiles(cleanupCtx, obsolete); err != nil {
			log.Printf("Migration committed, but cleanup failed: %v", err)
		}
	}
	return total, nil
}

// cleanupObsoleteFiles requires committed membership and an exclusive membershipMu.
// Call it with a separate bounded context after releasing mu.
func (ns *NetworkVideoContentService) cleanupObsoleteFiles(ctx context.Context, obsolete map[string][]*proto.ReadRequest) error {
	var result error
	for addr, requests := range obsolete {
		if len(requests) == 0 {
			continue
		}
		if err := ctx.Err(); err != nil {
			return errors.Join(result, err)
		}
		client, closeClient, err := ns.dialNode(ctx, addr)
		if err != nil {
			result = errors.Join(result, fmt.Errorf("connect to %s for cleanup: %w", addr, err))
			continue
		}
		for start := 0; start < len(requests); start += storageBatchSize {
			if err := ctx.Err(); err != nil {
				closeClient()
				return errors.Join(result, err)
			}
			batch := requests[start:min(start+storageBatchSize, len(requests))]
			rpcCtx, cancel := context.WithTimeout(ctx, migrationRPCTimeout)
			response, err := client.DeleteFiles(rpcCtx, &proto.DeleteFilesRequest{Requests: batch})
			cancel()
			if err != nil {
				result = errors.Join(result, fmt.Errorf("cleanup on %s at file %d: %w", addr, start, err))
				continue
			}
			if response == nil || response.Cnt != uint32(len(batch)) {
				result = errors.Join(result, fmt.Errorf("incomplete cleanup on %s: deleted %d of %d files", addr, response.GetCnt(), len(batch)))
			}
		}
		if err := closeClient(); err != nil {
			result = errors.Join(result, fmt.Errorf("close cleanup connection to %s: %w", addr, err))
		}
	}
	return result
}

func (ns *NetworkVideoContentService) listMigrationEntries(ctx context.Context, addr string) ([]*proto.FileEntry, error) {
	client, closeClient, err := ns.dialNode(ctx, addr)
	if err != nil {
		return nil, err
	}
	defer closeClient()

	rpcCtx, cancel := context.WithTimeout(ctx, migrationRPCTimeout)
	defer cancel()

	response, err := client.ListFiles(rpcCtx, &proto.BatchReadRequest{})
	if err != nil {
		return nil, err
	}

	if response == nil {
		return nil, errors.New("storage node returned an empty response")
	}

	return response.Entries, nil
}

func (ns *NetworkVideoContentService) migrateReplicas(
	ctx context.Context,
	currentServers map[string]struct{},
	currentRing, proposedRing []virtualNode,
	obsolete map[string][]*proto.ReadRequest,
) (int, error) {
	// File key -> physical node -> file metadata.
	inventory := make(map[string]map[string]*proto.FileEntry)

	for addr := range currentServers {
		entries, err := ns.listMigrationEntries(ctx, addr)
		if err != nil {
			return 0, err
		}

		for _, entry := range entries {
			if entry == nil {
				return 0, errors.New("missing file entry")
			}

			key := entry.VideoId + "/" + entry.Filename

			if inventory[key] == nil {
				inventory[key] = make(map[string]*proto.FileEntry)
			}

			inventory[key][addr] = entry
		}
	}

	// Source address -> destination address -> files.
	grouped := make(map[string]map[string][]*proto.FileEntry)

	for key, copies := range inventory {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		oldReplicas, err := findReplicaAddrs(key, currentRing)
		if err != nil {
			return 0, err
		}

		newReplicas, err := findReplicaAddrs(key, proposedRing)
		if err != nil {
			return 0, err
		}

		// Require existing replica placement before planned migration.
		for _, addr := range oldReplicas {
			if copies[addr] == nil {
				return 0, status.Errorf(codes.FailedPrecondition, "missing replica %s on %s", key, addr)
			}
		}

		sourceAddr := oldReplicas[0]
		entry := copies[sourceAddr]

		destinations := replicaDifference(newReplicas, oldReplicas)

		if grouped[sourceAddr] == nil {
			grouped[sourceAddr] = make(map[string][]*proto.FileEntry)
		}

		for _, destAddr := range destinations {
			grouped[sourceAddr][destAddr] = append(grouped[sourceAddr][destAddr], entry)
		}

		for _, addr := range replicaDifference(oldReplicas, newReplicas) {
			obsolete[addr] = append(obsolete[addr], &proto.ReadRequest{
				VideoId: entry.VideoId, Filename: entry.Filename,
			})
		}
	}

	total := 0

	for sourceAddr, destinations := range grouped {
		if len(destinations) == 0 {
			continue
		}

		written, err := ns.migrateReplicaSource(ctx, sourceAddr, destinations)
		total += written

		if err != nil {
			return total, err
		}
	}

	return total, nil
}

func (ns *NetworkVideoContentService) migrateReplicaSource(ctx context.Context, sourceAddr string, destinations map[string][]*proto.FileEntry) (int, error) {
	srcClient, closeSource, err := ns.dialNode(ctx, sourceAddr)
	if err != nil {
		return 0, err
	}
	defer closeSource()

	total := 0

	for destAddr, entries := range destinations {
		written, err := ns.migrateToDestination(ctx, srcClient, destAddr, entries)
		total += written

		if err != nil {
			return total, err
		}
	}

	return total, nil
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

				for i, entry := range readResponse.Entries {
					request := batch.requests[i]
					if entry == nil || entry.VideoId != request.VideoId || entry.Filename != request.Filename {
						results <- migrationResult{readTime: readTime, err: status.Error(codes.DataLoss, "migration returned unexpected files")}
						cancel()
						return
					}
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

func cloneStorageServers(source map[string]struct{}) map[string]struct{} {
	result := make(map[string]struct{}, len(source)+1)

	for addr := range source {
		result[addr] = struct{}{}
	}

	return result
}

func (ns *NetworkVideoContentService) migrateToDestination(ctx context.Context, srcClient storageRPCClient, destAddr string, entries []*proto.FileEntry) (int, error) {
	dstClient, closeDestination, err := ns.dialNode(ctx, destAddr)
	if err != nil {
		return 0, err
	}
	defer closeDestination()

	written, readTime, writeTime, err := migrateFilesBatch(ctx, srcClient, dstClient, entries)

	log.Printf("Migration to %s: read=%v, write=%v", destAddr, readTime, writeTime)

	if err != nil {
		return written, err
	}

	if written != len(entries) {
		return written, fmt.Errorf("migrated %d of %d files", written, len(entries))
	}

	return written, nil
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

	conn, err := ns.getConnection(address)
	if err != nil {
		return nil, nil, err
	}

	conn.Connect()

	for state := conn.GetState(); state != connectivity.Ready; state = conn.GetState() {
		if state == connectivity.TransientFailure || state == connectivity.Shutdown {
			return nil, nil, status.Error(codes.Unavailable, "storage node unavailable")
		}

		if !conn.WaitForStateChange(dialCtx, state) {
			return nil, nil, dialCtx.Err()
		}
	}

	if err := dialCtx.Err(); err != nil {
		return nil, nil, err
	}

	client := proto.NewVideoContentStorageServiceClient(conn)

	return client, func() error { return nil }, nil
}

func (ns *NetworkVideoContentService) ListNodes(ctx context.Context, req *proto.ListNodesRequest) (*proto.ListNodesResponse, error) {
	ns.membershipMu.RLock()
	defer ns.membershipMu.RUnlock()
	if ns.membershipUncertain {
		return nil, status.Error(codes.Unavailable, "cluster membership uncertain")
	}

	if err := ctx.Err(); err != nil {
		return nil, adminError(err)
	}
	ns.mu.RLock()
	defer ns.mu.RUnlock()

	nodes := membershipAddresses(ns.storageServers)
	return &proto.ListNodesResponse{Nodes: nodes}, nil
}
