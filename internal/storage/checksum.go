package storage

import (
	"encoding/binary"
	"hash/crc32"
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