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
	const source = "a:9001"
	const destination = "b:9002"
	s := NewNetworkVideoContentService([]string{source, destination})
	// The file grew after discovery. Its declared size still fits.
	entry := migrationEntryForOwner(t, source, []string{source, destination})
	entry.SizeBytes = 1
	entry.Data = make([]byte, storageBatchMaxBytes)
	dst := &fakeStorageRPCClient{}
	configureMigrationFakes(t, s, map[string]*fakeStorageRPCClient{
		source:      {readResponse: &proto.BatchReadResponse{Entries: []*proto.FileEntry{entry}}},
		destination: dst,
	})
	resp, err := s.RemoveNode(t.Context(), &proto.RemoveNodeRequest{NodeAddress: source})
	if err == nil || !strings.Contains(err.Error(), "exceeds batch size limit") || resp.GetMigratedFileCount() != 0 || len(dst.writeRequests) != 0 {
		t.Fatalf("unexpected migration result: %v, %v, %d writes", resp, err, len(dst.writeRequests))
	}
	if _, ok := s.storageServers[source]; !ok || len(s.storageServers) != 2 || s.FindStorageAddr(entry.VideoId+"/"+entry.Filename) != source {
		t.Fatalf("ring changed: %v", s.storageServers)
	}
}
