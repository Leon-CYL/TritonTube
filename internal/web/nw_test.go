package web

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"

	"tritontube/internal/proto"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var testStorageNodes = []string{
	"node-a:9001",
	"node-b:9002",
	"node-c:9003",
}

func TestHashStringToUint64(t *testing.T) {
	tests := []struct {
		name string
		key  string
		want uint64
	}{
		{
			name: "storage node",
			key:  "node-a:9001",
			want: 12545143070306242735,
		},
		{
			name: "manifest",
			key:  "video-a/manifest.mpd",
			want: 5268350921027833927,
		},
		{
			name: "segment",
			key:  "video-b/chunk-00001.m4s",
			want: 4711868119580278890,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := HashStringToUint64(tt.key); got != tt.want {
				t.Fatalf("HashStringToUint64(%q) = %d, want %d", tt.key, got, tt.want)
			}
		})
	}
}

func TestHashRingDeterministicPlacement(t *testing.T) {
	first := NewNetworkVideoContentService(testStorageNodes)
	second := NewNetworkVideoContentService(testStorageNodes)

	if !reflect.DeepEqual(first.ring, second.ring) {
		t.Fatal("hash ring construction is not deterministic")
	}

	for i := 0; i < 10000; i++ {
		key := testKey(i)

		if first.FindStorageAddr(key) != second.FindStorageAddr(key) {
			t.Fatalf("inconsistent placement for %s", key)
		}
	}
}

func TestHashRingPlacementDoesNotDependOnInputOrder(t *testing.T) {
	first := NewNetworkVideoContentService([]string{
		"node-a:9001",
		"node-b:9002",
		"node-c:9003",
	})
	second := NewNetworkVideoContentService([]string{
		"node-c:9003",
		"node-a:9001",
		"node-b:9002",
	})

	for i := 0; i < 10_000; i++ {
		key := testKey(i)
		firstOwner := first.FindStorageAddr(key)
		secondOwner := second.FindStorageAddr(key)
		if firstOwner != secondOwner {
			t.Fatalf(
				"placement for %q depends on constructor order: first=%q second=%q",
				key,
				firstOwner,
				secondOwner,
			)
		}
	}
}

func TestHashRingWraparound(t *testing.T) {
	ring := []virtualNode{
		{hash: 10, addr: "node-a"},
		{hash: 20, addr: "node-b"},
	}

	key := "video-1/segment.m4s"

	if HashStringToUint64(key) <= 20 {
		t.Fatal("invalid test key")
	}

	if got := findVirtualStorageAddr(key, ring); got != "node-a" {
		t.Fatalf("expected node-a, got %s", got)
	}
}

func TestHashRingExactMatch(t *testing.T) {
	key := "video-1/segment.m4s"
	hash := HashStringToUint64(key)

	ring := []virtualNode{
		{hash: hash - 1, addr: "node-a"},
		{hash: hash, addr: "node-b"},
	}

	if got := findVirtualStorageAddr(key, ring); got != "node-b" {
		t.Fatalf("expected node-b, got %s", got)
	}
}

func TestHashRingEmpty(t *testing.T) {
	ring := NewNetworkVideoContentService(nil)

	if got := ring.FindStorageAddr("video/manifest.mpd"); got != "" {
		t.Fatalf("empty ring returned %q, want empty address", got)
	}
}

func TestHashRingAddingNodeMovesOnlyKeysOwnedByNewNode(t *testing.T) {
	const keyCount = 10_000
	const newNode = "node-d:9004"

	before := NewNetworkVideoContentService(testStorageNodes)
	after := NewNetworkVideoContentService(appendCopy(testStorageNodes, newNode))

	moved := 0
	for i := 0; i < keyCount; i++ {
		key := testKey(i)
		oldOwner := before.FindStorageAddr(key)
		newOwner := after.FindStorageAddr(key)
		if oldOwner == newOwner {
			continue
		}

		moved++
		if newOwner != newNode {
			t.Fatalf(
				"adding %q moved key %q from %q to unrelated node %q",
				newNode,
				key,
				oldOwner,
				newOwner,
			)
		}
	}

	if moved == 0 || moved == keyCount {
		t.Fatalf("adding one node moved %d/%d keys; want a non-zero proper subset", moved, keyCount)
	}

	t.Logf("adding %s moved %d/%d keys (%.2f%%)", newNode, moved, keyCount, percentage(moved, keyCount))
}

func TestHashRingRemovingNodeMovesOnlyItsKeys(t *testing.T) {
	const keyCount = 10_000
	const removedNode = "node-b:9002"

	before := NewNetworkVideoContentService(testStorageNodes)
	after := NewNetworkVideoContentService([]string{
		"node-a:9001",
		"node-c:9003",
	})

	moved := 0
	for i := 0; i < keyCount; i++ {
		key := testKey(i)
		oldOwner := before.FindStorageAddr(key)
		newOwner := after.FindStorageAddr(key)
		if oldOwner == newOwner {
			continue
		}

		moved++
		if oldOwner != removedNode {
			t.Fatalf(
				"removing %q moved key %q previously owned by %q to %q",
				removedNode,
				key,
				oldOwner,
				newOwner,
			)
		}
	}

	if moved == 0 || moved == keyCount {
		t.Fatalf("removing one node moved %d/%d keys; want a non-zero proper subset", moved, keyCount)
	}

	t.Logf("removing %s moved %d/%d keys (%.2f%%)", removedNode, moved, keyCount, percentage(moved, keyCount))
}

func TestHashRingDistributionAcrossNodes(t *testing.T) {
	const keyCount = 100000

	singleRing := make([]virtualNode, 0, len(testStorageNodes))

	for _, addr := range testStorageNodes {
		singleRing = append(singleRing, virtualNode{hash: HashStringToUint64(addr), addr: addr})
	}

	sort.Slice(singleRing, func(i, j int) bool {
		return singleRing[i].hash < singleRing[j].hash
	})

	service := NewNetworkVideoContentService(testStorageNodes)

	singleCounts := make(map[string]int)
	virtualCounts := make(map[string]int)

	for i := 0; i < keyCount; i++ {
		key := testKey(i)

		singleCounts[findVirtualStorageAddr(key, singleRing)]++
		virtualCounts[service.FindStorageAddr(key)]++
	}

	singlePeak, virtualPeak := 0, 0
	for _, addr := range testStorageNodes {
		singlePeak = max(singlePeak, singleCounts[addr])
		virtualPeak = max(virtualPeak, virtualCounts[addr])
		if virtualCounts[addr] == 0 {
			t.Fatalf("no keys assigned to %s", addr)
		}
		before := float64(singleCounts[addr]) / keyCount * 100
		after := float64(virtualCounts[addr]) / keyCount * 100

		t.Logf("%s: single=%d (%.2f%%), virtual=%d (%.2f%%)", addr, singleCounts[addr], before, virtualCounts[addr], after)
	}
	// Compare this fixed set of addresses and keys, not arbitrary clusters.
	if virtualPeak >= singlePeak {
		t.Fatalf("peak load did not improve: single=%d virtual=%d", singlePeak, virtualPeak)
	}
}

func testKey(index int) string {
	return fmt.Sprintf("video-%05d/chunk-%05d.m4s", index/10, index)
}

func appendCopy(values []string, value string) []string {
	result := append([]string(nil), values...)
	return append(result, value)
}

func percentage(part, total int) float64 {
	return float64(part) * 100 / float64(total)
}

type fakeStorageRPCClient struct {
	mu            sync.Mutex
	readResponse  *proto.BatchReadResponse
	readErr       error
	writeResponse *proto.BatchWriteResponse
	writeErr      error

	writeRequests  []*proto.BatchWriteRequest
	deleteRequests []*proto.DeleteFilesRequest
	deleteErr      error
	unexpectedRead *proto.BatchReadResponse
}

func (client *fakeStorageRPCClient) DeleteFiles(ctx context.Context, req *proto.DeleteFilesRequest, _ ...grpc.CallOption) (*proto.DeleteFilesResponse, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.deleteRequests = append(client.deleteRequests, req)
	if client.deleteErr != nil {
		return nil, client.deleteErr
	}
	return &proto.DeleteFilesResponse{Cnt: uint32(len(req.Requests))}, ctx.Err()
}

func (client *fakeStorageRPCClient) DeleteVideo(ctx context.Context, _ *proto.DeleteVideoRequest, _ ...grpc.CallOption) (*proto.DeleteVideoResponse, error) {
	return &proto.DeleteVideoResponse{}, ctx.Err()
}

func (client *fakeStorageRPCClient) ListFiles(
	context.Context,
	*proto.BatchReadRequest,
	...grpc.CallOption,
) (*proto.BatchReadResponse, error) {
	return client.readResponse, client.readErr
}

func (client *fakeStorageRPCClient) ReadFile(
	_ context.Context,
	request *proto.ReadRequest,
	_ ...grpc.CallOption,
) (*proto.ReadResponse, error) {
	if client.readErr != nil {
		return nil, client.readErr
	}
	if client.readResponse == nil {
		return nil, nil
	}
	for _, entry := range client.readResponse.Entries {
		if entry.VideoId == request.VideoId && entry.Filename == request.Filename {
			return &proto.ReadResponse{Data: entry.Data}, nil
		}
	}
	return nil, fmt.Errorf("file not found: %s/%s", request.VideoId, request.Filename)
}

func (client *fakeStorageRPCClient) ReadFiles(
	_ context.Context,
	request *proto.BatchReadRequest,
	_ ...grpc.CallOption,
) (*proto.BatchReadResponse, error) {
	if client.unexpectedRead != nil {
		return client.unexpectedRead, nil
	}
	if client.readErr != nil || client.readResponse == nil || len(request.Requests) == 0 {
		return client.readResponse, client.readErr
	}
	entries := make([]*proto.FileEntry, 0, len(request.Requests))
	for _, requested := range request.Requests {
		for _, entry := range client.readResponse.Entries {
			if entry.VideoId == requested.VideoId && entry.Filename == requested.Filename {
				entries = append(entries, entry)
				break
			}
		}
	}
	return &proto.BatchReadResponse{Entries: entries}, nil
}

func (client *fakeStorageRPCClient) WriteFile(
	_ context.Context,
	request *proto.WriteRequest,
	_ ...grpc.CallOption,
) (*proto.WriteResponse, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.writeRequests = append(client.writeRequests, &proto.BatchWriteRequest{Entries: []*proto.FileEntry{{
		VideoId: request.VideoId, Filename: request.Filename, Data: request.Data,
	}}})
	if client.writeErr != nil {
		return nil, client.writeErr
	}
	if client.writeResponse != nil && client.writeResponse.Cnt == 0 {
		return nil, errors.New("single-file write failed")
	}
	return &proto.WriteResponse{}, nil
}

func (client *fakeStorageRPCClient) WriteFiles(
	_ context.Context,
	request *proto.BatchWriteRequest,
	_ ...grpc.CallOption,
) (*proto.BatchWriteResponse, error) {
	client.mu.Lock()
	defer client.mu.Unlock()
	client.writeRequests = append(client.writeRequests, request)
	if client.writeResponse != nil || client.writeErr != nil {
		return client.writeResponse, client.writeErr
	}
	return &proto.BatchWriteResponse{Cnt: uint32(len(request.Entries))}, nil
}

func configureMigrationFakes(
	t *testing.T,
	service *NetworkVideoContentService,
	clients map[string]*fakeStorageRPCClient,
) {
	t.Helper()

	service.dialStorageNode = func(address string) (storageRPCClient, func() error, error) {
		client, ok := clients[address]
		if !ok {
			return nil, nil, fmt.Errorf("no fake client for %s", address)
		}
		return client, func() error { return nil }, nil
	}
}

func TestWriteBatchGroupsFilesByReplicaAndBoundsRPCSize(t *testing.T) {
	nodes := append([]string{"node-d:9004"}, testStorageNodes...)
	service := NewNetworkVideoContentService(nodes)
	clients := make(map[string]*fakeStorageRPCClient, len(nodes))
	for _, address := range nodes {
		clients[address] = &fakeStorageRPCClient{}
	}
	configureMigrationFakes(t, service, clients)

	files := make([]ContentFile, 0, 25)
	for index := range 25 {
		files = append(files, ContentFile{
			VideoID:  "video",
			Filename: fmt.Sprintf("chunk-%05d.m4s", index),
			Data:     []byte{byte(index)},
		})
	}

	written, err := service.WriteBatch(t.Context(), files)
	if err != nil {
		t.Fatalf("WriteBatch failed: %v", err)
	}
	if written != len(files) {
		t.Fatalf("WriteBatch count = %d, want %d", written, len(files))
	}
	type placement struct{ key, address string }
	pending := make(map[placement]bool)
	for _, file := range files {
		key := file.VideoID + "/" + file.Filename
		replicas, err := service.FindReplicas(key)
		if err != nil {
			t.Fatal(err)
		}
		for _, address := range replicas {
			pending[placement{key, address}] = true
		}
	}
	if len(pending) != 3*len(files) {
		t.Fatal("expected three distinct replicas per file")
	}
	for address, client := range clients {
		for _, request := range client.writeRequests {
			if len(request.Entries) > storageBatchSize {
				t.Fatalf("batch sent to %s contains %d files, limit %d", address, len(request.Entries), storageBatchSize)
			}
			for _, entry := range request.Entries {
				key := entry.VideoId + "/" + entry.Filename
				target := placement{key, address}
				if !pending[target] {
					t.Fatalf("unexpected or duplicate write of %s to %s", key, address)
				}
				delete(pending, target)
			}
		}
	}
	if len(pending) != 0 {
		t.Fatalf("missing replica writes: %v", pending)
	}
}

func TestAddNodeFirstNode(t *testing.T) {
	service := NewNetworkVideoContentService(nil)
	dialed := ""
	service.dialStorageNode = func(address string) (storageRPCClient, func() error, error) {
		dialed = address
		return &fakeStorageRPCClient{}, func() error { return nil }, nil
	}

	const address = "node-a:9001"
	response, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: address})
	if err != nil {
		t.Fatalf("AddNode failed: %v", err)
	}
	if response.MigratedFileCount != 0 {
		t.Fatalf("migrated count = %d, want 0", response.MigratedFileCount)
	}
	if dialed != address {
		t.Fatalf("verified node = %q, want %q", dialed, address)
	}
	if got := service.FindStorageAddr("video/manifest.mpd"); got != address {
		t.Fatalf("new ring owner = %q, want %q", got, address)
	}
}

func TestAddNodeRejectsDuplicate(t *testing.T) {
	const address = "node-a:9001"
	service := NewNetworkVideoContentService([]string{address})
	service.dialStorageNode = func(string) (storageRPCClient, func() error, error) {
		t.Fatal("duplicate node should not be dialed")
		return nil, nil, nil
	}

	_, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: address})
	if status.Code(err) != codes.AlreadyExists {
		t.Fatalf("want AlreadyExists, got %v", err)
	}
}

func TestAddNodeCopiesOnlyReassignedFiles(t *testing.T) {
	const sourceAddress = "node-a:9001"
	const destinationAddress = "node-d:9004"

	entries := make([]*proto.FileEntry, 0, 100)
	for i := 0; i < 100; i++ {
		entries = append(entries, &proto.FileEntry{
			VideoId:  fmt.Sprintf("video-%d", i),
			Filename: "segment.m4s",
			Data:     []byte(fmt.Sprintf("data-%d", i)),
		})
	}

	source := &fakeStorageRPCClient{
		readResponse: &proto.BatchReadResponse{Entries: entries},
	}
	destination := &fakeStorageRPCClient{}
	service := NewNetworkVideoContentService([]string{sourceAddress})
	configureMigrationFakes(t, service, map[string]*fakeStorageRPCClient{
		sourceAddress:      source,
		destinationAddress: destination,
	})

	proposed := NewNetworkVideoContentService([]string{sourceAddress, destinationAddress})
	expected := make(map[string]bool)
	for _, entry := range entries {
		key := entry.VideoId + "/" + entry.Filename
		if proposed.FindStorageAddr(key) == destinationAddress {
			expected[key] = true
		}
	}
	if len(expected) == 0 {
		t.Fatal("test data produced no files assigned to the destination")
	}

	response, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: destinationAddress})
	if err != nil {
		t.Fatalf("AddNode failed: %v", err)
	}
	if response.MigratedFileCount != int32(len(expected)) {
		t.Fatalf("migrated count = %d, want %d", response.MigratedFileCount, len(expected))
	}
	writtenRequests := 0
	for _, request := range destination.writeRequests {
		writtenRequests += len(request.Entries)
	}
	if writtenRequests != len(expected) {
		t.Fatalf("destination batch entries = %d, want %d", writtenRequests, len(expected))
	}

	for _, request := range destination.writeRequests {
		for _, entry := range request.Entries {
			key := entry.VideoId + "/" + entry.Filename
			if !expected[key] {
				t.Fatalf("AddNode copied file not assigned to destination: %s", key)
			}
			delete(expected, key)
		}
	}
	if len(expected) != 0 {
		t.Fatalf("AddNode omitted %d reassigned files", len(expected))
	}
	if _, exists := service.storageServers[destinationAddress]; !exists {
		t.Fatal("destination was not published after successful migration")
	}
}

func TestAddNodeWithNoFilesToMove(t *testing.T) {
	const sourceAddress = "node-a:9001"
	const destinationAddress = "node-d:9004"

	source := &fakeStorageRPCClient{
		readResponse: &proto.BatchReadResponse{},
	}
	destination := &fakeStorageRPCClient{}
	service := NewNetworkVideoContentService([]string{sourceAddress})
	configureMigrationFakes(t, service, map[string]*fakeStorageRPCClient{
		sourceAddress:      source,
		destinationAddress: destination,
	})

	response, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: destinationAddress})
	if err != nil {
		t.Fatalf("AddNode failed: %v", err)
	}
	if response.MigratedFileCount != 0 {
		t.Fatalf("migrated count = %d, want 0", response.MigratedFileCount)
	}
	if len(destination.writeRequests) != 0 {
		t.Fatalf("empty migration made %d WriteFile calls, want 0", len(destination.writeRequests))
	}
	if _, exists := service.storageServers[destinationAddress]; !exists {
		t.Fatal("destination was not published after empty migration")
	}
}

func TestAddNodeFailureKeepsOldRing(t *testing.T) {
	const sourceAddress = "node-a:9001"
	const destinationAddress = "node-d:9004"
	migrationErr := errors.New("migration failed")

	tests := []struct {
		name        string
		source      *fakeStorageRPCClient
		destination *fakeStorageRPCClient
	}{
		{
			name: "source read failure",
			source: &fakeStorageRPCClient{
				readErr: migrationErr,
			},
			destination: &fakeStorageRPCClient{},
		},
		{
			name: "destination write failure",
			source: &fakeStorageRPCClient{
				readResponse: &proto.BatchReadResponse{Entries: []*proto.FileEntry{
					migrationEntryForOwner(t, destinationAddress, []string{sourceAddress, destinationAddress}),
				}},
			},
			destination: &fakeStorageRPCClient{writeErr: migrationErr},
		},
		{
			name: "partial destination write",
			source: &fakeStorageRPCClient{
				readResponse: &proto.BatchReadResponse{Entries: []*proto.FileEntry{
					migrationEntryForOwner(t, destinationAddress, []string{sourceAddress, destinationAddress}),
				}},
			},
			destination: &fakeStorageRPCClient{
				writeResponse: &proto.BatchWriteResponse{Cnt: 0},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := NewNetworkVideoContentService([]string{sourceAddress})
			oldRing := append([]virtualNode(nil), service.ring...)
			oldServers := cloneStorageServers(service.storageServers)
			configureMigrationFakes(t, service, map[string]*fakeStorageRPCClient{
				sourceAddress:      tt.source,
				destinationAddress: tt.destination,
			})

			_, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: destinationAddress})
			if status.Code(err) != codes.Internal {
				t.Fatalf("want Internal, got %v", err)
			}
			if !reflect.DeepEqual(service.ring, oldRing) {
				t.Fatalf("virtual ring changed after failure: got %v want %v", service.ring, oldRing)
			}
			if !reflect.DeepEqual(service.storageServers, oldServers) {
				t.Fatalf("storage servers changed after failure: got %v want %v", service.storageServers, oldServers)
			}
		})
	}
}

func TestRemoveNodeMigratesAllFilesBeforePublishingRing(t *testing.T) {
	const sourceAddress = "node-a:9001"
	const destinationAddress = "node-b:9002"

	entries := migrationEntriesForOwner(t, sourceAddress, []string{sourceAddress, destinationAddress}, 2)
	source := &fakeStorageRPCClient{
		readResponse: &proto.BatchReadResponse{Entries: entries},
	}
	destination := &fakeStorageRPCClient{}
	service := NewNetworkVideoContentService([]string{sourceAddress, destinationAddress})
	configureMigrationFakes(t, service, map[string]*fakeStorageRPCClient{
		sourceAddress:      source,
		destinationAddress: destination,
	})

	response, err := service.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: sourceAddress})
	if err != nil {
		t.Fatalf("RemoveNode failed: %v", err)
	}
	if response.MigratedFileCount != int32(len(entries)) {
		t.Fatalf("migrated count = %d, want %d", response.MigratedFileCount, len(entries))
	}
	writtenRequests := 0
	for _, request := range destination.writeRequests {
		writtenRequests += len(request.Entries)
	}
	if writtenRequests != len(entries) {
		t.Fatalf("destination did not receive all files: %+v", destination.writeRequests)
	}
	if _, exists := service.storageServers[destinationAddress]; !exists {
		t.Fatal("destination node missing")
	}
	if len(service.storageServers) != 1 || len(service.ring) != virtualNodesPerNode || service.ring[0].addr != destinationAddress {
		t.Fatalf("ring after removal = %v / %v", service.ring, service.storageServers)
	}
}

func TestRemoveNodeFailureKeepsOldRing(t *testing.T) {
	const sourceAddress = "node-a:9001"
	const destinationAddress = "node-b:9002"

	migrationEntry := migrationEntryForOwner(t, sourceAddress, []string{sourceAddress, destinationAddress})

	tests := []struct {
		name        string
		source      *fakeStorageRPCClient
		destination *fakeStorageRPCClient
	}{
		{
			name: "source read failure",
			source: &fakeStorageRPCClient{
				readErr: errors.New("read failed"),
			},
			destination: &fakeStorageRPCClient{},
		},
		{
			name: "destination write failure",
			source: &fakeStorageRPCClient{
				readResponse: &proto.BatchReadResponse{Entries: []*proto.FileEntry{migrationEntry}},
			},
			destination: &fakeStorageRPCClient{
				writeErr: errors.New("write failed"),
			},
		},
		{
			name: "partial destination write",
			source: &fakeStorageRPCClient{
				readResponse: &proto.BatchReadResponse{Entries: []*proto.FileEntry{migrationEntry}},
			},
			destination: &fakeStorageRPCClient{
				writeResponse: &proto.BatchWriteResponse{Cnt: 0},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := NewNetworkVideoContentService([]string{sourceAddress, destinationAddress})
			oldRing := append([]virtualNode(nil), service.ring...)
			oldServers := cloneStorageServers(service.storageServers)
			configureMigrationFakes(t, service, map[string]*fakeStorageRPCClient{
				sourceAddress:      tt.source,
				destinationAddress: tt.destination,
			})

			_, err := service.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: sourceAddress})
			if status.Code(err) != codes.Internal {
				t.Fatalf("want Internal, got %v", err)
			}
			if !reflect.DeepEqual(service.ring, oldRing) ||
				!reflect.DeepEqual(service.storageServers, oldServers) {
				t.Fatal("ring changed after failed removal")
			}
		})
	}
}

func TestRemoveEmptyNode(t *testing.T) {
	const sourceAddress = "node-a:9001"
	const destinationAddress = "node-b:9002"

	source := &fakeStorageRPCClient{
		readResponse: &proto.BatchReadResponse{},
	}
	destination := &fakeStorageRPCClient{}
	service := NewNetworkVideoContentService([]string{sourceAddress, destinationAddress})
	configureMigrationFakes(t, service, map[string]*fakeStorageRPCClient{
		sourceAddress:      source,
		destinationAddress: destination,
	})

	response, err := service.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: sourceAddress})
	if err != nil {
		t.Fatalf("RemoveNode failed: %v", err)
	}
	if response.MigratedFileCount != 0 {
		t.Fatalf("migrated count = %d, want 0", response.MigratedFileCount)
	}
	if len(destination.writeRequests) != 0 {
		t.Fatalf("empty removal made %d WriteFile calls, want 0", len(destination.writeRequests))
	}
}

func TestAddNodeUnreachableDestinationKeepsOldRing(t *testing.T) {
	const sourceAddress = "node-a:9001"
	const destinationAddress = "node-d:9004"

	service := NewNetworkVideoContentService([]string{sourceAddress})
	oldRing := append([]virtualNode(nil), service.ring...)
	oldServers := cloneStorageServers(service.storageServers)
	service.dialStorageNode = func(address string) (storageRPCClient, func() error, error) {
		if address == destinationAddress {
			return nil, nil, status.Error(codes.Unavailable, "connection refused")
		}
		return &fakeStorageRPCClient{}, func() error { return nil }, nil
	}

	_, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: destinationAddress})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("want Unavailable, got %v", err)
	}
	if !reflect.DeepEqual(service.ring, oldRing) ||
		!reflect.DeepEqual(service.storageServers, oldServers) {
		t.Fatal("ring changed after destination verification failed")
	}
}

func TestRemoveNodeValidation(t *testing.T) {
	t.Run("last node", func(t *testing.T) {
		service := NewNetworkVideoContentService([]string{"node-a:9001"})
		_, err := service.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: "node-a:9001"})
		if status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("want FailedPrecondition, got %v", err)
		}
	})

	t.Run("unknown node", func(t *testing.T) {
		service := NewNetworkVideoContentService([]string{"node-a:9001", "node-b:9002"})
		_, err := service.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: "unknown:9003"})
		if status.Code(err) != codes.NotFound {
			t.Fatalf("want NotFound, got %v", err)
		}
	})
}

func migrationEntryForOwner(t *testing.T, owner string, nodes []string) *proto.FileEntry {
	t.Helper()

	return migrationEntriesForOwner(t, owner, nodes, 1)[0]
}

func migrationEntriesForOwner(t *testing.T, owner string, nodes []string, count int) []*proto.FileEntry {
	t.Helper()
	var entries []*proto.FileEntry
	ring := NewNetworkVideoContentService(nodes)
	for i := 0; i < 10_000; i++ {
		entry := &proto.FileEntry{
			VideoId:  fmt.Sprintf("migration-video-%d", i),
			Filename: "segment.m4s",
			Data:     []byte("data"),
		}
		if ring.FindStorageAddr(entry.VideoId+"/"+entry.Filename) == owner {
			entries = append(entries, entry)
			if len(entries) == count {
				return entries
			}
		}
	}

	t.Fatalf("could not find a test key owned by %s", owner)
	return nil
}

func TestConcurrentMembershipReadsAndChanges(t *testing.T) {
	const initialNode = "node-a:9001"
	addedNodes := []string{
		"node-d:9004",
		"node-e:9005",
		"node-f:9006",
	}

	service := NewNetworkVideoContentService([]string{initialNode})
	clients := map[string]*fakeStorageRPCClient{
		initialNode: {readResponse: &proto.BatchReadResponse{}},
	}
	for _, address := range addedNodes {
		clients[address] = &fakeStorageRPCClient{
			readResponse: &proto.BatchReadResponse{},
		}
	}
	configureMigrationFakes(t, service, clients)

	stopReaders := make(chan struct{})
	var readers sync.WaitGroup
	for reader := 0; reader < 8; reader++ {
		readers.Add(1)
		go func(reader int) {
			defer readers.Done()

			for iteration := 0; ; iteration++ {
				select {
				case <-stopReaders:
					return
				default:
				}

				key := fmt.Sprintf("reader-%d/video-%d/manifest.mpd", reader, iteration)
				_ = service.FindStorageAddr(key)

				response, err := service.ListNodes(t.Context(), &proto.ListNodesRequest{})
				if err != nil {
					t.Errorf("ListNodes failed: %v", err)
					return
				}
				if len(response.Nodes) == 0 {
					t.Error("ListNodes returned no nodes during additions")
					return
				}
			}
		}(reader)
	}

	errs := make(chan error, len(addedNodes))
	var additions sync.WaitGroup
	for _, address := range addedNodes {
		address := address
		additions.Add(1)
		go func() {
			defer additions.Done()
			_, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: address})
			errs <- err
		}()
	}

	additions.Wait()
	close(errs)

	_, removalErr := service.RemoveNode(
		t.Context(),
		&proto.RemoveNodeRequest{NodeAddress: addedNodes[0]},
	)

	close(stopReaders)
	readers.Wait()

	for err := range errs {
		if err != nil {
			t.Fatalf("AddNode failed: %v", err)
		}
	}
	if removalErr != nil {
		t.Fatalf("RemoveNode failed: %v", removalErr)
	}

	response, err := service.ListNodes(t.Context(), &proto.ListNodesRequest{})
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	wantNodes := len(addedNodes)
	if len(response.Nodes) != wantNodes {
		t.Fatalf("ListNodes returned %d nodes, want %d", len(response.Nodes), wantNodes)
	}
}

type cancelOnReadClient struct {
	*fakeStorageRPCClient
	cancel context.CancelFunc
}

func (c cancelOnReadClient) ReadFiles(ctx context.Context, req *proto.BatchReadRequest, opts ...grpc.CallOption) (*proto.BatchReadResponse, error) {
	response, err := c.fakeStorageRPCClient.ReadFiles(ctx, req, opts...)
	c.cancel()
	return response, err
}

func TestMigrationCancellationErrorPriority(t *testing.T) {
	entries := []*proto.FileEntry{{VideoId: "video", Filename: "manifest.mpd"}}
	for _, readErr := range []error{nil, errors.New("read failed")} {
		ctx, cancel := context.WithCancel(t.Context())
		source := cancelOnReadClient{&fakeStorageRPCClient{readResponse: &proto.BatchReadResponse{Entries: entries}, readErr: readErr}, cancel}
		dest := &fakeStorageRPCClient{}
		written, _, _, err := migrateFilesBatch(ctx, source, dest, entries)
		cancel()
		want := readErr
		if want == nil {
			want = context.Canceled
		}
		if !errors.Is(err, want) || written != 0 || len(dest.writeRequests) != 0 {
			t.Fatalf("read error %v: got %v, %d files, %d writes, want %v and no writes", readErr, err, written, len(dest.writeRequests), want)
		}
	}
}

func TestAddFirstNodeCanceledDuringDial(t *testing.T) {
	service := NewNetworkVideoContentService(nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service.dialStorageNode = func(string) (storageRPCClient, func() error, error) {
		cancel()
		return &fakeStorageRPCClient{}, func() error { return nil }, nil
	}
	resp, err := service.AddNode(ctx, &proto.AddNodeRequest{NodeAddress: testStorageNodes[0]})
	if status.Code(err) != codes.Canceled || resp == nil || resp.MigratedFileCount != 0 {
		t.Fatalf("AddNode returned %v, %v, want zero migrated files and cancellation", resp, err)
	}
	if len(service.ring) != 0 || len(service.storageServers) != 0 {
		t.Fatal("canceled first node was published")
	}
}

func TestVirtualNodeMigrationRoundTrip(t *testing.T) {
	const added = "node-d:9004"
	service := NewNetworkVideoContentService(testStorageNodes)
	expanded := NewNetworkVideoContentService(appendCopy(testStorageNodes, added))
	clients := make(map[string]*fakeStorageRPCClient)
	for _, addr := range appendCopy(testStorageNodes, added) {
		clients[addr] = &fakeStorageRPCClient{readResponse: &proto.BatchReadResponse{}}
	}
	configureMigrationFakes(t, service, clients)
	// Select one reassigned key from each physical source.
	for i := 0; i < 10000; i++ {
		video := fmt.Sprintf("video-%d", i)
		key := video + "/chunk"
		owner := service.FindStorageAddr(key)
		listing := clients[owner].readResponse
		if len(listing.Entries) == 0 && expanded.FindStorageAddr(key) == added {
			listing.Entries = append(listing.Entries, &proto.FileEntry{VideoId: video, Filename: "chunk", Data: []byte(video)})
		}
	}
	add, err := service.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: added})
	if err != nil || int(add.GetMigratedFileCount()) != len(testStorageNodes) {
		t.Fatalf("add: %v, %v", add, err)
	}
	for _, req := range clients[added].writeRequests {
		clients[added].readResponse.Entries = append(clients[added].readResponse.Entries, req.Entries...)
	}
	remove, err := service.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: added})
	if err != nil || remove.GetMigratedFileCount() != add.GetMigratedFileCount() {
		t.Fatalf("remove: %v, %v", remove, err)
	}
	for _, addr := range testStorageNodes {
		c := clients[addr]
		if len(c.writeRequests) != 1 || !reflect.DeepEqual(c.writeRequests[0].Entries, c.readResponse.Entries) {
			t.Fatalf("original files were not restored to %s", addr)
		}
	}
}

func TestMigrationRejectsUnexpectedFiles(t *testing.T) {
	nodes := testStorageNodes[:2]
	entries := migrationEntriesForOwner(t, nodes[0], nodes, 2)
	for name, returned := range map[string][]*proto.FileEntry{
		"reordered":      {entries[1], entries[0]},
		"nil":            {nil, entries[1]},
		"wrong filename": {{VideoId: entries[0].VideoId, Filename: "wrong"}, entries[1]},
	} {
		t.Run(name, func(t *testing.T) {
			s := NewNetworkVideoContentService(nodes)
			source := &fakeStorageRPCClient{readResponse: &proto.BatchReadResponse{Entries: entries}, unexpectedRead: &proto.BatchReadResponse{Entries: returned}}
			dest := &fakeStorageRPCClient{}
			configureMigrationFakes(t, s, map[string]*fakeStorageRPCClient{nodes[0]: source, nodes[1]: dest})
			oldRing := append([]virtualNode(nil), s.ring...)
			_, err := s.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: nodes[0]})
			if status.Code(err) != codes.DataLoss {
				t.Fatalf("want DataLoss, got %v", err)
			}
			if !reflect.DeepEqual(oldRing, s.ring) || len(source.deleteRequests) != 0 || len(dest.writeRequests) != 0 {
				t.Fatal("unexpected files affected placement or storage")
			}
		})
	}
}

func TestObsoleteFilesRequireAcknowledgment(t *testing.T) {
	nodes := testStorageNodes[:2]
	s := NewNetworkVideoContentService(nodes)
	entries := migrationEntriesForOwner(t, nodes[0], nodes, storageBatchSize+1)
	source := &fakeStorageRPCClient{readResponse: &proto.BatchReadResponse{Entries: entries}}
	dest := &fakeStorageRPCClient{writeErr: errors.New("write failed")}
	configureMigrationFakes(t, s, map[string]*fakeStorageRPCClient{nodes[0]: source, nodes[1]: dest})
	obsolete := make(map[string][]*proto.ReadRequest)
	proposed := NewNetworkVideoContentService(nodes[1:]).ring
	if _, err := s.migrateSource(t.Context(), nodes[0], s.ring, proposed, obsolete); err == nil || len(obsolete) != 0 || len(source.deleteRequests) != 0 {
		t.Fatalf("failed migration: %v, obsolete %v", err, obsolete)
	}
	dest.writeErr = nil
	if _, err := s.migrateSource(t.Context(), nodes[0], s.ring, proposed, obsolete); err != nil {
		t.Fatal(err)
	}
	if len(obsolete[nodes[0]]) != len(entries) {
		t.Fatalf("obsolete: %v", obsolete)
	}
	for i, req := range obsolete[nodes[0]] {
		if req.VideoId != entries[i].VideoId || req.Filename != entries[i].Filename {
			t.Fatalf("wrong obsolete file: %v", req)
		}
	}
	if _, err := s.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: nodes[0]}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.ring, proposed) || len(source.deleteRequests) != 0 {
		t.Fatal("expected new ring with source copies retained")
	}
	// Exercise the future cleanup path explicitly, without enabling it in production.
	s.membershipMu.Lock()
	defer s.membershipMu.Unlock()
	source.deleteErr = errors.New("delete failed")
	err := s.cleanupObsoleteFiles(t.Context(), obsolete)
	if !errors.Is(err, source.deleteErr) || len(source.deleteRequests) != 2 || len(source.deleteRequests[0].Requests) != storageBatchSize || len(source.deleteRequests[1].Requests) != 1 {
		t.Fatalf("cleanup did not attempt both batches: %v", err)
	}
}

func TestMembershipWaitsForActiveUpload(t *testing.T) {
	s := NewNetworkVideoContentService([]string{"source", "second", "third"})
	source := &fakeStorageRPCClient{readResponse: &proto.BatchReadResponse{}}
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	s.dialStorageNode = func(addr string) (storageRPCClient, func() error, error) {
		if addr == "source" {
			select {
			case <-entered:
			default:
				close(entered)
				<-release
			}
			return source, func() error { return nil }, nil
		}
		return &fakeStorageRPCClient{readResponse: &proto.BatchReadResponse{}}, func() error { return nil }, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	upload := make(chan error, 1)
	go func() { upload <- s.Write(ctx, "video", "segment", []byte("data")) }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("upload never reached storage")
	}
	migration := make(chan error, 1)
	go func() { _, err := s.AddNode(ctx, &proto.AddNodeRequest{NodeAddress: "new"}); migration <- err }()
	// A queued writer blocks new readers while the upload holds its read lock.
	for s.membershipMu.TryRLock() {
		s.membershipMu.RUnlock()
		select {
		case err := <-migration:
			t.Fatalf("migration finished during upload: %v", err)
		case <-ctx.Done():
			t.Fatal("migration did not queue")
		default:
			runtime.Gosched()
		}
	}
	unblock()
	for _, done := range []chan error{upload, migration} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal("operations did not finish")
		}
	}
}
