package storage

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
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