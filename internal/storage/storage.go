package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"tritontube/internal/proto"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const temporaryFilePrefix = ".tritontube-tmp-"

type StorageServer struct {
	proto.UnimplementedVideoContentStorageServiceServer
	basePath string
}

func NewStorageServer(base string) *StorageServer {
	if err := os.MkdirAll(base, os.ModePerm); err != nil {
		fmt.Printf("Failed to create storage directory: %v\n", err)
		return nil
	}

	return &StorageServer{
		basePath: base,
	}
}

// Helper function that create a tmp file, write data to tmp file, sync tmp file, rename file to filePath and delete tmp
func atomicWriteFile(filePath string, data []byte) error {
	dir := filepath.Dir(filePath)

	tmp, err := os.CreateTemp(dir, temporaryFilePrefix+"*")
	if err != nil {
		return err
	}

	defer os.Remove(tmp.Name())
	defer tmp.Close()

	if _, err := tmp.Write(data); err != nil {
		return err
	}

	if err := tmp.Chmod(0644); err != nil {
		return err
	}

	if err := tmp.Sync(); err != nil {
		return err
	}

	if err := tmp.Close(); err != nil {
		return err
	}

	return os.Rename(tmp.Name(), filePath)
}

func storageError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "operation canceled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	case errors.Is(err, syscall.ENOSPC):
		return status.Error(codes.ResourceExhausted, "insufficient storage space")
	default:
		log.Printf("Storage operation failed: %v", err)
		return status.Error(codes.Internal, "storage operation failed")
	}
}

func readStoredFile(path string) ([]byte, error) {
	data, err := readChecksummedFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, status.Error(codes.NotFound, "file not found")
	}
	return data, storageError(err)
}

// WriteFile writes a single file to the server's storage directory.
func (ss *StorageServer) WriteFile(ctx context.Context, req *proto.WriteRequest) (*proto.WriteResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, storageError(err)
	}
	filePath, err := ss.filePath(req.GetVideoId(), req.GetFilename())
	if err != nil {
		return nil, err
	}

	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		return nil, storageError(err)
	}

	if err := writeChecksummedFile(filePath, req.Data); err != nil {
		return nil, storageError(err)
	}

	return &proto.WriteResponse{}, nil
}

// WriteFiles writes a batch of files to the server's storage directory.
func (ss *StorageServer) WriteFiles(ctx context.Context, req *proto.BatchWriteRequest) (*proto.BatchWriteResponse, error) {
	var count uint32

	if err := ctx.Err(); err != nil {
		return &proto.BatchWriteResponse{}, storageError(err)
	}

	for _, entry := range req.GetEntries() {
		if err := ctx.Err(); err != nil {
			return &proto.BatchWriteResponse{Cnt: count}, storageError(err)
		}

		filePath, err := ss.filePath(entry.GetVideoId(), entry.GetFilename())
		if err != nil {
			return &proto.BatchWriteResponse{Cnt: count}, err
		}

		if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
			return &proto.BatchWriteResponse{Cnt: count}, storageError(err)
		}

		if err := writeChecksummedFile(filePath, entry.Data); err != nil {
			return &proto.BatchWriteResponse{Cnt: count}, storageError(err)
		}
		count++
	}

	return &proto.BatchWriteResponse{Cnt: count}, nil
}

// ReadFile reads a single file from the server's storage directory.
func (ss *StorageServer) ReadFile(ctx context.Context, req *proto.ReadRequest) (*proto.ReadResponse, error) {
	if err := ctx.Err(); err != nil {
		return nil, storageError(err)
	}
	filePath, err := ss.filePath(req.GetVideoId(), req.GetFilename())
	if err != nil {
		return nil, err
	}

	start := time.Now()
	data, err := readStoredFile(filePath)
	if err != nil {
		return nil, err
	}

	fileReadTime := time.Since(start)
	if os.Getenv("QUIET_CONTENT_READ_LOGS") != "true" {
		log.Printf("Filesystem read time: %.3f ms", float64(fileReadTime)/float64(time.Millisecond))
	}

	return &proto.ReadResponse{Data: data}, nil
}

// ReadFiles reads requested files, or every stored file when the request is empty.
func (ss *StorageServer) ReadFiles(ctx context.Context, req *proto.BatchReadRequest) (*proto.BatchReadResponse, error) {
	if len(req.GetRequests()) > 0 {
		entries := make([]*proto.FileEntry, 0, len(req.Requests))
		for _, request := range req.Requests {
			if err := ctx.Err(); err != nil {
				return &proto.BatchReadResponse{Entries: entries}, storageError(err)
			}

			filePath, err := ss.filePath(request.GetVideoId(), request.GetFilename())
			if err != nil {
				return &proto.BatchReadResponse{Entries: entries}, err
			}

			data, err := readStoredFile(filePath)
			if err != nil {
				return &proto.BatchReadResponse{}, err
			}

			entries = append(entries, &proto.FileEntry{
				VideoId: request.VideoId, Filename: request.Filename, Data: data,
			})
		}
		return &proto.BatchReadResponse{Entries: entries}, nil
	}

	entries := make([]*proto.FileEntry, 0)

	err := filepath.WalkDir(ss.basePath, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if entry.IsDir() {
			return nil
		}

		if strings.HasPrefix(entry.Name(), temporaryFilePrefix) {
			return nil
		}

		relativePath, err := filepath.Rel(ss.basePath, path)
		if err != nil {
			return err
		}

		parts := splitStoredPath(relativePath)
		if len(parts) != 2 {
			log.Printf("Storage: Skipping file outside a video directory: %s\n", path)
			return nil
		}

		data, err := readStoredFile(path)
		if err != nil {
			return err
		}

		entries = append(entries, &proto.FileEntry{
			VideoId:  parts[0],
			Filename: parts[1],
			Data:     data,
		})
		return nil
	})

	if err != nil {
		return &proto.BatchReadResponse{}, storageError(err)
	}

	log.Printf("Storage: Found %d files\n", len(entries))
	return &proto.BatchReadResponse{Entries: entries}, nil
}

// ListFiles lists stored file identifiers and sizes without reading their contents.
func (ss *StorageServer) ListFiles(ctx context.Context, req *proto.BatchReadRequest) (*proto.BatchReadResponse, error) {
	entries := make([]*proto.FileEntry, 0)

	err := filepath.WalkDir(ss.basePath, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if entry.IsDir() {
			return nil
		}

		if strings.HasPrefix(entry.Name(), temporaryFilePrefix) {
			return nil
		}

		relativePath, err := filepath.Rel(ss.basePath, path)
		if err != nil {
			return err
		}

		parts := splitStoredPath(relativePath)
		if len(parts) != 2 {
			log.Printf("Storage: Skipping file outside a video directory: %s\n", path)
			return nil
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Size() < checksumSize {
			return status.Error(codes.DataLoss, "invalid stored file size")
		}
		entries = append(entries, &proto.FileEntry{
			VideoId:   parts[0],
			Filename:  parts[1],
			SizeBytes: uint64(info.Size() - checksumSize),
		})
		return nil
	})

	if err != nil {
		return &proto.BatchReadResponse{Entries: entries}, storageError(err)
	}

	return &proto.BatchReadResponse{Entries: entries}, nil
}

func (ss *StorageServer) DeleteVideo(ctx context.Context, req *proto.DeleteVideoRequest) (*proto.DeleteVideoResponse, error) {

	if err := ctx.Err(); err != nil {
		return nil, storageError(err)
	}

	videoID := req.GetVideoId()

	if videoID == "" || videoID == "." || videoID == ".." ||
		strings.ContainsAny(videoID, `/\`) ||
		strings.ContainsRune(videoID, 0) {

		return nil, status.Error(codes.InvalidArgument, "invalid video ID")
	}

	videoPath := filepath.Join(ss.basePath, videoID)

	if err := os.RemoveAll(videoPath); err != nil {
		return nil, storageError(err)
	}

	return &proto.DeleteVideoResponse{}, nil
}

func (ss *StorageServer) filePath(videoID, filename string) (string, error) {
	if videoID == "" || filename == "" {
		return "", status.Error(codes.InvalidArgument, "video ID and filename must not be empty")
	}

	if strings.HasPrefix(filepath.Base(filename), temporaryFilePrefix) {
		return "", status.Error(codes.InvalidArgument, "reserved filename prefix")
	}

	basePath, err := filepath.Abs(ss.basePath)
	if err != nil {
		return "", storageError(err)
	}
	filePath := filepath.Join(basePath, videoID, filename)
	relativePath, err := filepath.Rel(basePath, filePath)
	if err != nil {
		return "", storageError(err)
	}
	if relativePath == ".." || len(relativePath) >= 3 && relativePath[:3] == ".."+string(filepath.Separator) {
		return "", status.Error(codes.InvalidArgument, "file path escapes storage directory")
	}

	return filePath, nil
}

func splitStoredPath(path string) []string {
	for i, char := range path {
		if char == filepath.Separator {
			return []string{path[:i], path[i+1:]}
		}
	}
	return nil
}

// DeleteFiles counts each requested file that is absent after the operation.
func (ss *StorageServer) DeleteFiles(ctx context.Context, req *proto.DeleteFilesRequest) (*proto.DeleteFilesResponse, error) {
	var count uint32
	for _, request := range req.GetRequests() {
		if err := ctx.Err(); err != nil {
			return nil, storageError(err)
		}
		id, name := request.GetVideoId(), request.GetFilename()
		if id == "." || id == ".." || strings.ContainsAny(id, `/\`) || name == "." || !fs.ValidPath(name) || strings.Contains(name, `\`) {
			return nil, status.Error(codes.InvalidArgument, "invalid deletion path")
		}
		path, err := ss.filePath(id, name)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(path)
		if err == nil {
			if !info.Mode().IsRegular() {
				return nil, status.Error(codes.InvalidArgument, "expected a regular file")
			}
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, storageError(err)
		}
		count++
	}
	return &proto.DeleteFilesResponse{Cnt: count}, nil
}
