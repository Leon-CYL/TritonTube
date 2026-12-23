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

// WriteFile writes a single file to the server's storage directory.
func (ss *StorageServer) WriteFile(ctx context.Context, req *proto.WriteRequest) (*proto.WriteResponse, error) {
	if err := ctx.Err(); err != nil {
		return &proto.WriteResponse{}, err
	}
	filePath, err := ss.filePath(req.VideoId, req.Filename)
	if err != nil {
		return &proto.WriteResponse{}, err
	}

	if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
		log.Printf("Storage: Create directory failed: %v\n", err)
		return &proto.WriteResponse{}, err
	}

	if err := atomicWriteFile(filePath, req.Data); err != nil {
		log.Printf("Storage: Write file failed: %v\n", err)
		return &proto.WriteResponse{}, err
	}

	return &proto.WriteResponse{}, nil
}

// WriteFiles writes a batch of files to the server's storage directory.
func (ss *StorageServer) WriteFiles(ctx context.Context, req *proto.BatchWriteRequest) (*proto.BatchWriteResponse, error) {
	var count uint32
	for _, entry := range req.Entries {
		if err := ctx.Err(); err != nil {
			return &proto.BatchWriteResponse{Cnt: count}, err
		}

		filePath, err := ss.filePath(entry.VideoId, entry.Filename)
		if err != nil {
			return &proto.BatchWriteResponse{Cnt: count}, err
		}

		if err := os.MkdirAll(filepath.Dir(filePath), 0755); err != nil {
			log.Printf("Storage: Create directory failed: %v\n", err)
			return &proto.BatchWriteResponse{Cnt: count}, err
		}

		if err := atomicWriteFile(filePath, entry.Data); err != nil {
			log.Printf("Storage: Write file failed: %v\n", err)
			return &proto.BatchWriteResponse{Cnt: count}, err
		}
		count++
	}

	return &proto.BatchWriteResponse{Cnt: count}, nil
}

// ReadFile reads a single file from the server's storage directory.
func (ss *StorageServer) ReadFile(ctx context.Context, req *proto.ReadRequest) (*proto.ReadResponse, error) {
	if err := ctx.Err(); err != nil {
		return &proto.ReadResponse{}, err
	}
	filePath, err := ss.filePath(req.VideoId, req.Filename)
	if err != nil {
		return &proto.ReadResponse{Data: nil}, err
	}

	start := time.Now()
	data, err := os.ReadFile(filePath)
	if err != nil {
		log.Printf("Storage: Read file failed: %v\n", err)
		return &proto.ReadResponse{Data: nil}, err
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
				return &proto.BatchReadResponse{Entries: entries}, err
			}

			filePath, err := ss.filePath(request.VideoId, request.Filename)
			if err != nil {
				return &proto.BatchReadResponse{Entries: entries}, err
			}

			data, err := os.ReadFile(filePath)
			if err != nil {
				return &proto.BatchReadResponse{Entries: entries}, fmt.Errorf("read %q: %w", filePath, err)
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

		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %q: %w", path, err)
		}

		entries = append(entries, &proto.FileEntry{
			VideoId:  parts[0],
			Filename: parts[1],
			Data:     data,
		})
		return nil
	})

	if err != nil {
		log.Printf("Storage: Read files failed: %v\n", err)
		return &proto.BatchReadResponse{Entries: entries}, err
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
		entries = append(entries, &proto.FileEntry{
			VideoId:   parts[0],
			Filename:  parts[1],
			SizeBytes: uint64(info.Size()),
		})
		return nil
	})

	if err != nil {
		return &proto.BatchReadResponse{Entries: entries}, err
	}

	return &proto.BatchReadResponse{Entries: entries}, nil
}

func (ss *StorageServer) DeleteVideo(ctx context.Context, req *proto.DeleteVideoRequest) (*proto.DeleteVideoResponse, error) {

    if err := ctx.Err(); err != nil {
        return nil, err
    }

    videoID := req.GetVideoId()

    if videoID == "" || videoID == "." || videoID == ".." ||
        strings.ContainsAny(videoID, `/\`) ||
        strings.ContainsRune(videoID, 0) {

        return nil, fmt.Errorf("invalid video ID")
    }

    videoPath := filepath.Join(ss.basePath, videoID)

    if err := os.RemoveAll(videoPath); err != nil {
        return nil, err
    }

    return &proto.DeleteVideoResponse{}, nil
}

func (ss *StorageServer) filePath(videoID, filename string) (string, error) {
	if videoID == "" || filename == "" {
		return "", fmt.Errorf("video ID and filename must not be empty")
	}

	if strings.HasPrefix(filepath.Base(filename), temporaryFilePrefix) {
		return "", errors.New("reserved filename prefix")
	}

	basePath, err := filepath.Abs(ss.basePath)
	if err != nil {
		return "", err
	}
	filePath := filepath.Join(basePath, videoID, filename)
	relativePath, err := filepath.Rel(basePath, filePath)
	if err != nil {
		return "", err
	}
	if relativePath == ".." || len(relativePath) >= 3 && relativePath[:3] == ".."+string(filepath.Separator) {
		return "", fmt.Errorf("file path escapes storage directory")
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

func isDirectoryNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}
