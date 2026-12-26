package storage

import (
	"encoding/binary"
	"hash/crc32"
	"os"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const checksumSize = 4

var checksumTable = crc32.MakeTable(crc32.Castagnoli)

func encodeStoredFile(data []byte) []byte {
	encoded := make([]byte, checksumSize+len(data))

	checksum := crc32.Checksum(data, checksumTable)

	binary.BigEndian.PutUint32(encoded[:checksumSize], checksum)
	copy(encoded[checksumSize:], data)

	return encoded
}

func writeChecksummedFile(filePath string, data []byte) error {
	return atomicWriteFile(filePath, encodeStoredFile(data))
}

func decodeStoredFile(encoded []byte) ([]byte, error) {
	if len(encoded) < checksumSize {
		return nil, status.Error(codes.DataLoss, "file checksum header missing")
	}

	expected := binary.BigEndian.Uint32(encoded[:checksumSize])
	data := encoded[checksumSize:]

	actual := crc32.Checksum(data, checksumTable)

	if expected != actual {
		checksumFailures.Inc()
		return nil, status.Error(codes.DataLoss, "CRC32C checksum mismatch")
	}

	return data, nil
}

func readChecksummedFile(filePath string) ([]byte, error) {
	encoded, err := os.ReadFile(filePath)
	if err != nil {
		return nil, err
	}

	return decodeStoredFile(encoded)
}
