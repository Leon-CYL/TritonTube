package web

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

type recordingContentService struct {
	files map[string][]byte
	order []string
}

func (service *recordingContentService) Read(string, string) ([]byte, error) {
	return nil, nil
}

func (service *recordingContentService) Write(videoID, filename string, data []byte) error {
	service.files[videoID+"/"+filename] = data
	service.order = append(service.order, filename)
	return nil
}

func TestStoreDASHFilesSequentially(t *testing.T) {
	dashDir := t.TempDir()
	const fileCount = 17
	for index := range fileCount {
		filename := fmt.Sprintf("chunk-%05d.m4s", index)
		if err := os.WriteFile(filepath.Join(dashDir, filename), []byte(filename), 0644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	entries, err := os.ReadDir(dashDir)
	if err != nil {
		t.Fatalf("read fixture directory: %v", err)
	}

	content := &recordingContentService{files: make(map[string][]byte)}
	server := &server{contentService: content}
	written, expected, err := server.storeDASHFiles("video", dashDir, entries)
	if err != nil {
		t.Fatalf("storeDASHFiles failed: %v", err)
	}
	if written != fileCount || expected != fileCount {
		t.Fatalf("counts = written %d expected %d, want %d", written, expected, fileCount)
	}
	if len(content.files) != fileCount {
		t.Fatalf("stored files = %d, want %d", len(content.files), fileCount)
	}
	for i, entry := range entries {
		if content.order[i] != entry.Name() {
			t.Fatalf("write %d = %s, want %s", i, content.order[i], entry.Name())
		}
	}
}
