package web

import (
	"context"
	"time"
)

type VideoStatus string

const (
	VideoUploading VideoStatus = "UPLOADING"
	VideoReady     VideoStatus = "READY"
	VideoFailed    VideoStatus = "FAILED"
)

type VideoMetadata struct {
	Id         string      `json:"video_id"`
	UploadedAt time.Time   `json:"uploaded_at"`
	Status     VideoStatus `json:"status"`
}

type VideoMetadataService interface {
	Read(id string) (*VideoMetadata, error)
	List() ([]VideoMetadata, error)
	BeginUpload(ctx context.Context, videoID string) (int64, error)
	CompleteUpload(ctx context.Context, videoID string, revision int64) error
	FailUpload(ctx context.Context, videoID string, revision int64) error
}

type ContentFile struct {
	VideoID  string
	Filename string
	Data     []byte
}

type VideoContentService interface {
	Read(videoId string, filename string) ([]byte, error)
	Write(videoId string, filename string, data []byte) error
	WriteBatch(files []ContentFile) (int, error)
}
