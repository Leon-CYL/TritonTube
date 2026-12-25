package web

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	gproto "google.golang.org/protobuf/proto"
	"tritontube/internal/proto"
)

func TestSerializedBatchLimits(t *testing.T) {
	const mib = 1 << 20
	data := make([]byte, 16*mib)
	for _, tc := range []struct {
		name         string
		count, bytes int
		want         []int
		reject       bool
	}{
		{"empty", 0, 0, nil, false},
		{"four small files", 4, mib, []int{4}, false},
		{"count limit", 5, 0, []int{4, 1}, false},
		{"protobuf overhead splits three five MiB files", 4, 5 * mib, []int{2, 2}, false},
		{"two large files", 2, 8 * mib, []int{1, 1}, false},
		{"overhead alone exceeds limit", 1, 15 * mib, nil, true},
		{"oversized file", 1, 16 * mib, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, listing []*proto.FileEntry
			for i := 0; i < tc.count; i++ {
				name := fmt.Sprintf("chunk-%d", i)
				writes = append(writes, &proto.FileEntry{VideoId: "video", Filename: name, Data: data[:tc.bytes]})
				listing = append(listing, &proto.FileEntry{VideoId: "video", Filename: name, SizeBytes: uint64(tc.bytes)})
			}
			check := func(batches [][]*proto.FileEntry, err error) {
				t.Helper()
				if (err != nil) != tc.reject {
					t.Fatalf("unexpected error result: %v", err)
				}
				var sizes []int
				for _, batch := range batches {
					sizes = append(sizes, len(batch))
				}
				if !reflect.DeepEqual(sizes, tc.want) {
					t.Fatalf("batch counts %v, want %v", sizes, tc.want)
				}
			}
			check(splitStorageBatches(writes))
			check(splitMigrationBatches(listing))
			if !tc.reject {
				for i, e := range listing {
					size, err := migrationEntrySize(e)
					actual := gproto.Size(&proto.BatchReadResponse{Entries: writes[i : i+1]})
					if err != nil || size != actual {
						t.Fatalf("estimated %d bytes, actual %d, error %v", size, actual, err)
					}
				}
			}
		})
	}
}

func TestOversizedMigrationResponseKeepsRing(t *testing.T) {
	entry := migrationEntryForOwner(t, fourthNode, expandedNodes)
	// The file grew after discovery. Its declared size still fits.
	entry.SizeBytes = 1
	entry.Data = make([]byte, storageBatchMaxBytes)
	s, clients := replicaFixture(t, expandedNodes, []*proto.FileEntry{entry})
	resp, err := s.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: fourthNode})
	if err == nil || !strings.Contains(err.Error(), "exceeds batch size limit") || resp.GetMigratedFileCount() != 0 {
		t.Fatalf("unexpected migration result: %v, %v", resp, err)
	}
	for _, c := range clients {
		if len(c.writeRequests) != 0 {
			t.Fatal("oversized batch was sent")
		}
	}
	if _, ok := s.storageServers[fourthNode]; !ok || len(s.storageServers) != 4 || s.FindStorageAddr(entry.VideoId+"/"+entry.Filename) != fourthNode {
		t.Fatalf("ring changed: %v", s.storageServers)
	}
}
