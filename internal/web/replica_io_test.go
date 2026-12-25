package web

import (
	"reflect"
	"testing"

	"tritontube/internal/proto"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestWriteBatchRequiresEveryReplicaAcknowledgment(t *testing.T) {
	s, clients := replicaFixture(t, testStorageNodes, nil)
	clients[testStorageNodes[1]].writeResponse = &proto.BatchWriteResponse{Cnt: 0}
	files := []ContentFile{{VideoID: "clip", Filename: "chunk", Data: []byte("data")}}
	count, err := s.WriteBatch(t.Context(), files)
	if err == nil || count != 0 {
		t.Fatalf("short acknowledgment returned count %d, error %v", count, err)
	}
	for _, addr := range testStorageNodes {
		if len(clients[addr].writeRequests) != 1 {
			t.Fatalf("expected one write to %s", addr)
		}
	}
}

func TestReadReplicaFailover(t *testing.T) {
	entry := &proto.FileEntry{VideoId: "clip", Filename: "chunk", Data: []byte("data")}
	s, clients := replicaFixture(t, testStorageNodes, []*proto.FileEntry{entry})
	replicas, err := s.FindReplicas("clip/chunk")
	if err != nil {
		t.Fatal(err)
	}
	dial := s.dialStorageNode
	var attempts []string
	s.dialStorageNode = func(addr string) (storageRPCClient, func() error, error) {
		attempts = append(attempts, addr)
		return dial(addr)
	}
	for i, code := range []codes.Code{codes.DataLoss, codes.Unavailable, codes.DataLoss} {
		clients[replicas[i]].readErr = status.Error(code, "injected failure")
		attempts = nil
		data, err := s.Read(t.Context(), "clip", "chunk")
		if !reflect.DeepEqual(attempts, replicas[:min(i+2, len(replicas))]) {
			t.Fatalf("read order %v, replicas %v", attempts, replicas)
		}
		if i == 2 {
			if status.Code(err) != codes.DataLoss || data != nil {
				t.Fatalf("no healthy copies: %q, %v", data, err)
			}
		} else if err != nil || string(data) != "data" {
			t.Fatalf("after %d failures: %q, %v", i+1, data, err)
		}
	}
}
