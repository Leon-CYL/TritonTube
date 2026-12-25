package web

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"tritontube/internal/proto"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const fourthNode = "node-d:9004"

var expandedNodes = append(append([]string{}, testStorageNodes...), fourthNode)

type saveFunc func(context.Context, []string, []string) error

func (f saveFunc) SaveMembership(ctx context.Context, old, next []string) error {
	return f(ctx, old, next)
}

func replicaFixture(t *testing.T, nodes []string, entries []*proto.FileEntry) (*NetworkVideoContentService, map[string]*fakeStorageRPCClient) {
	t.Helper()
	s := NewNetworkVideoContentService(nodes)
	clients := map[string]*fakeStorageRPCClient{}
	for _, addr := range expandedNodes {
		clients[addr] = &fakeStorageRPCClient{readResponse: &proto.BatchReadResponse{}}
	}
	for _, e := range entries {
		replicas, err := s.FindReplicas(e.VideoId + "/" + e.Filename)
		if err != nil {
			t.Fatal(err)
		}
		for _, addr := range replicas {
			listing := clients[addr].readResponse
			listing.Entries = append(listing.Entries, e)
		}
	}
	configureMigrationFakes(t, s, clients)
	return s, clients
}

// Replay acknowledged RPCs so the next inventory sees the actual placement.
func checkReplicaPlacement(t *testing.T, s *NetworkVideoContentService, clients map[string]*fakeStorageRPCClient, entries []*proto.FileEntry) int {
	t.Helper()
	writes := 0
	for addr, c := range clients {
		files := map[string]*proto.FileEntry{}
		for _, e := range c.readResponse.Entries {
			files[e.VideoId] = e
		}
		for _, batch := range c.writeRequests {
			for _, e := range batch.Entries {
				if files[e.VideoId] != nil {
					t.Fatalf("duplicate write on %s: %s", addr, e.VideoId)
				}
				files[e.VideoId] = e
				writes++
			}
		}
		for _, batch := range c.deleteRequests {
			for _, r := range batch.Requests {
				if e := files[r.VideoId]; e == nil || e.Filename != r.Filename {
					t.Fatalf("wrong deletion on %s: %v", addr, r)
				}
				delete(files, r.VideoId)
			}
		}
		c.writeRequests = nil
		c.deleteRequests = nil
		c.readResponse.Entries = nil
		for _, e := range entries {
			replicas, err := s.FindReplicas(e.VideoId + "/" + e.Filename)
			if err != nil || len(replicas) != 3 {
				t.Fatalf("replicas %v: %v", replicas, err)
			}
			got := files[e.VideoId]
			if (got != nil) != containsAddr(replicas, addr) || got != nil && !reflect.DeepEqual(e, got) {
				t.Fatalf("wrong copy of %s on %s", e.VideoId, addr)
			}
			if got != nil {
				c.readResponse.Entries = append(c.readResponse.Entries, got)
			}
			delete(files, e.VideoId)
		}
		if len(files) != 0 {
			t.Fatalf("unexpected copies on %s", addr)
		}
	}
	return writes
}

func TestVirtualNodeMigrationRoundTrip(t *testing.T) {
	for _, n := range []int{0, 100} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var entries []*proto.FileEntry
			for i := 0; i < n; i++ {
				entries = append(entries, &proto.FileEntry{VideoId: fmt.Sprintf("video-%d", i), Filename: "chunk", Data: []byte{byte(i)}})
			}
			s, clients := replicaFixture(t, testStorageNodes, entries)
			committed := testStorageNodes
			s.SetMembershipStore(saveFunc(func(_ context.Context, old, next []string) error {
				if !reflect.DeepEqual(old, committed) || !reflect.DeepEqual(old, membershipAddresses(s.storageServers)) {
					t.Fatal("old membership changed before commit")
				}
				for _, c := range clients {
					if len(c.deleteRequests) > 0 {
						t.Fatal("cleanup before commit")
					}
				}
				committed = next
				return nil
			}))
			add, err := s.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: fourthNode})
			if err != nil || !reflect.DeepEqual(committed, expandedNodes) {
				t.Fatalf("add: %v, membership %v", err, committed)
			}
			moved := checkReplicaPlacement(t, s, clients, entries)
			if int(add.MigratedFileCount) != moved || n > 0 && (moved == 0 || moved >= n) {
				t.Fatalf("add count %d, wrote %d of %d", add.MigratedFileCount, moved, n)
			}
			remove, err := s.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: fourthNode})
			if err != nil || !reflect.DeepEqual(committed, testStorageNodes) {
				t.Fatalf("remove: %v, membership %v", err, committed)
			}
			if int(remove.MigratedFileCount) != moved || checkReplicaPlacement(t, s, clients, entries) != moved {
				t.Fatal("removal did not restore the moved replicas")
			}
		})
	}
}

func TestReplicaMigrationFailureKeepsOldRing(t *testing.T) {
	entry := migrationEntryForOwner(t, fourthNode, expandedNodes)
	for _, nodes := range [][]string{testStorageNodes, expandedNodes} {
		for _, tc := range []struct {
			name string
			code codes.Code
		}{
			{"inventory", codes.Internal}, {"missing", codes.FailedPrecondition}, {"checksum", codes.DataLoss}, {"write", codes.Internal}, {"short write", codes.Internal}, {"commit", codes.Unavailable},
		} {
			t.Run(fmt.Sprintf("%d/%s", len(nodes), tc.name), func(t *testing.T) {
				s, clients := replicaFixture(t, nodes, []*proto.FileEntry{entry})
				oldRing := append([]virtualNode(nil), s.ring...)
				source := clients[s.FindStorageAddr(entry.VideoId+"/"+entry.Filename)]
				failure := errors.New("injected failure")
				saved := false
				s.SetMembershipStore(saveFunc(func(context.Context, []string, []string) error { saved = true; return failure }))
				switch tc.name {
				case "inventory":
					source.readErr = failure
				case "missing":
					source.readResponse.Entries = nil
				case "checksum":
					source.batchReadErr = status.Error(codes.DataLoss, "CRC32C mismatch")
				case "write", "short write":
					for _, c := range clients {
						if tc.name == "write" {
							c.writeErr = failure
						} else {
							c.writeResponse = &proto.BatchWriteResponse{}
						}
					}
				}
				var err error
				if len(nodes) == 3 {
					_, err = s.AddNode(t.Context(), &proto.AddNodeRequest{NodeAddress: fourthNode})
				} else {
					_, err = s.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: fourthNode})
				}
				if status.Code(err) != tc.code || saved != (tc.name == "commit") {
					t.Fatalf("want %s, got %v, save attempted %t", tc.code, err, saved)
				}
				if !reflect.DeepEqual(oldRing, s.ring) || !reflect.DeepEqual(nodes, membershipAddresses(s.storageServers)) {
					t.Fatal("failed migration changed membership")
				}
				for _, c := range clients {
					if len(c.deleteRequests) != 0 {
						t.Fatal("failed migration deleted source copies")
					}
				}
			})
		}
	}
}

func TestMigrationRejectsUnexpectedFiles(t *testing.T) {
	entries := migrationEntriesForOwner(t, fourthNode, expandedNodes, 2)
	for name, returned := range map[string][]*proto.FileEntry{
		"reordered":      {entries[1], entries[0]},
		"nil":            {nil, entries[1]},
		"wrong filename": {{VideoId: entries[0].VideoId, Filename: "wrong"}, entries[1]},
	} {
		t.Run(name, func(t *testing.T) {
			source := &fakeStorageRPCClient{unexpectedRead: &proto.BatchReadResponse{Entries: returned}}
			dest := &fakeStorageRPCClient{}
			_, _, _, err := migrateFilesBatch(t.Context(), source, dest, entries)
			if status.Code(err) != codes.DataLoss || len(dest.writeRequests) != 0 {
				t.Fatalf("invalid batch: %v, writes %d", err, len(dest.writeRequests))
			}
		})
	}
}

func TestObsoleteFilesRequireDurableMembership(t *testing.T) {
	entries := migrationEntriesForOwner(t, fourthNode, expandedNodes, storageBatchSize+1)
	s, clients := replicaFixture(t, expandedNodes, entries)
	source := clients[fourthNode]
	resp, err := s.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: fourthNode})
	if err != nil || int(resp.GetMigratedFileCount()) != len(entries) || len(source.deleteRequests) != 0 {
		t.Fatalf("in-memory migration: %v, %v", resp, err)
	}
	// Cleanup should continue with subsequent batches even after one fails.
	obsolete := map[string][]*proto.ReadRequest{}
	for _, e := range entries {
		obsolete[fourthNode] = append(obsolete[fourthNode], &proto.ReadRequest{VideoId: e.VideoId, Filename: e.Filename})
	}
	s.membershipMu.Lock()
	defer s.membershipMu.Unlock()
	source.deleteErr = errors.New("delete failed")
	err = s.cleanupObsoleteFiles(t.Context(), obsolete)
	if !errors.Is(err, source.deleteErr) || len(source.deleteRequests) != 2 || len(source.deleteRequests[0].Requests) != storageBatchSize || len(source.deleteRequests[1].Requests) != 1 {
		t.Fatalf("cleanup did not attempt both batches: %v", err)
	}
}
