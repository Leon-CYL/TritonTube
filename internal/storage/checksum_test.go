package storage

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"tritontube/internal/proto"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestWriteChecksummedFile(t *testing.T) {
	data := []byte("123456789")
	path := filepath.Join(t.TempDir(), "segment.m4s")

	if err := writeChecksummedFile(path, data); err != nil {
		t.Fatal(err)
	}

	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(stored) != checksumSize+len(data) {
		t.Fatal("incorrect stored file size")
	}

	checksum := binary.BigEndian.Uint32(stored[:checksumSize])

	if checksum != 0xe3069283 {
		t.Fatalf("incorrect CRC32C: %08x", checksum)
	}

	if !bytes.Equal(stored[checksumSize:], data) {
		t.Fatal("original payload changed")
	}
}

func TestChecksumRoundTrip(t *testing.T) {
	original := []byte("TritonTube video segment")
	encoded := encodeStoredFile(original)
	decoded, err := decodeStoredFile(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, decoded) {
		t.Fatal("payload changed after checksum encoding and decoding")
	}
}

func TestCorruptStoredFile(t *testing.T) {
	server := newServer(t)
	ctx := t.Context()
	good := &proto.ReadRequest{VideoId: "video", Filename: "a"}
	bad := &proto.ReadRequest{VideoId: "video", Filename: "b"}
	for _, req := range []*proto.ReadRequest{good, bad} {
		if _, err := server.WriteFile(ctx, &proto.WriteRequest{VideoId: req.VideoId, Filename: req.Filename, Data: []byte("segment")}); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(server.basePath, bad.VideoId, bad.Filename)
	encoded := encodeStoredFile([]byte("segment"))
	encoded[checksumSize] ^= 1
	if err := os.WriteFile(path, encoded, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ListFiles(ctx, &proto.BatchReadRequest{}); err != nil {
		t.Fatalf("listing should only check size: %v", err)
	}
	if _, err := server.ReadFile(ctx, bad); status.Code(err) != codes.DataLoss {
		t.Fatalf("ReadFile: got %v, want DataLoss", err)
	}
	for _, req := range []*proto.BatchReadRequest{{Requests: []*proto.ReadRequest{good, bad}}, {}} {
		resp, err := server.ReadFiles(ctx, req)
		if status.Code(err) != codes.DataLoss || len(resp.GetEntries()) != 0 {
			t.Fatalf("ReadFiles: got %v, %v, want no entries and DataLoss", resp, err)
		}
	}
	if err := os.Truncate(path, checksumSize-1); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ListFiles(ctx, &proto.BatchReadRequest{}); status.Code(err) != codes.DataLoss {
		t.Fatalf("ListFiles: got %v, want DataLoss", err)
	}
}

func TestChecksumCorruption(t *testing.T) {
	original := []byte("TritonTube video segment")

	tests := []struct {
		name    string
		corrupt func([]byte) []byte
	}{
		{
			name: "payload corruption",
			corrupt: func(data []byte) []byte {
				data[checksumSize] ^= 0x01
				return data
			},
		},
		{
			name: "checksum corruption",
			corrupt: func(data []byte) []byte {
				data[0] ^= 0x01
				return data
			},
		},
		{
			name: "truncated header",
			corrupt: func(data []byte) []byte {
				return data[:checksumSize-1]
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			encoded := tt.corrupt(encodeStoredFile(original))

			_, err := decodeStoredFile(encoded)

			if status.Code(err) != codes.DataLoss {
				t.Fatalf("expected DataLoss, got %v", err)
			}
		})
	}
}
