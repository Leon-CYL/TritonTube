package web

import (
	"context"
	"reflect"
	"testing"
	"time"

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
		want := replicas[:min(i+2, len(replicas))]
		if i == 2 {
			// The second replica was unavailable on the previous request.
			want = []string{replicas[0], replicas[2], replicas[1]}
		}
		if !reflect.DeepEqual(attempts, want) {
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

func TestReadCooldown(t *testing.T) {
	entry := &proto.FileEntry{VideoId: "clip", Filename: "chunk", Data: []byte("ok")}
	s, clients := replicaFixture(t, testStorageNodes, []*proto.FileEntry{entry})
	nodes, err := s.FindReplicas("clip/chunk")
	if err != nil {
		t.Fatal(err)
	}
	primary := nodes[0]
	clients[primary].readErr = status.Error(codes.DeadlineExceeded, "stalled")
	read := func() {
		t.Helper()
		data, err := s.Read(t.Context(), "clip", "chunk")
		if err != nil || string(data) != "ok" {
			t.Fatalf("read %q: %v", data, err)
		}
	}
	read()
	until := s.unavailableUntil[primary]
	if !until.After(time.Now()) {
		t.Fatal("missing cooldown")
	}
	if got := s.readOrder(nodes, time.Now()); got[0] != nodes[1] || got[2] != primary {
		t.Fatalf("order %v", got)
	}
	clients[primary].readErr = nil
	for _, addr := range nodes[1:] {
		clients[addr].readErr = status.Error(codes.Unavailable, "offline")
	}
	read() // The cooling primary is the last good copy.
	if got := s.readOrder(nodes, time.Now()); !reflect.DeepEqual(got, nodes) {
		t.Fatalf("all cooling: %v", got)
	}
	read()
	if got := s.readOrder(nodes, until.Add(replicaCooldown)); !reflect.DeepEqual(got, nodes) || len(s.unavailableUntil) != 0 {
		t.Fatal("cooldown did not expire")
	}
}

func TestCallerCancellationDoesNotCoolReplica(t *testing.T) {
	s, _ := replicaFixture(t, testStorageNodes, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s.dialStorageNode = func(string) (storageRPCClient, func() error, error) {
		cancel()
		return nil, nil, context.DeadlineExceeded
	}
	if _, err := s.Read(ctx, "clip", "chunk"); err != context.Canceled || len(s.unavailableUntil) != 0 {
		t.Fatalf("err=%v cooldowns=%v", err, s.unavailableUntil)
	}
}
