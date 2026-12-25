package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

const (
	videoMetadataPrefix  = "/tritontube/videos/"
	clusterMembershipKey = "/tritontube/cluster/membership"
	metadataTimeout      = 5 * time.Second
)

type EtcdVideoMetadataService struct {
	etcdClient *clientv3.Client
}

var errUploadReservationChanged = errors.New("upload reservation changed")
var ErrVideoExists = errors.New("video ID already exists")

var _ VideoMetadataService = (*EtcdVideoMetadataService)(nil)

func NewEtcdVideoMetadataService(nodes []string) (*EtcdVideoMetadataService, error) {
	client, err := clientv3.New(clientv3.Config{
		Endpoints: nodes,
	})

	if err != nil {
		fmt.Printf("Client Error: %v\n", err)
		return nil, err
	}

	return &EtcdVideoMetadataService{
		etcdClient: client,
	}, nil
}

func videoMetadataKey(videoID string) string {
	return videoMetadataPrefix + videoID
}

func (es *EtcdVideoMetadataService) Close() error {
	return es.etcdClient.Close()
}

func (es *EtcdVideoMetadataService) Read(ctx context.Context, videoId string) (*VideoMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	res, err := es.etcdClient.Get(ctx, videoMetadataKey(videoId))

	if err != nil {
		fmt.Printf("Read Error: %v\n", err)
		return nil, err
	}

	if len(res.Kvs) == 0 {
		fmt.Printf("etcd: Key is not found: %v\n", videoId)
		return nil, nil
	}

	var metadata VideoMetadata
	err = json.Unmarshal(res.Kvs[0].Value, &metadata)
	if err != nil {
		return nil, fmt.Errorf("failed to parse metadata for %s: %w", videoId, err)
	}

	return &metadata, nil
}

func (es *EtcdVideoMetadataService) BeginUpload(ctx context.Context, videoID string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()

	metadata := VideoMetadata{
		Id:     videoID,
		Status: VideoUploading,
	}

	value, err := json.Marshal(metadata)
	if err != nil {
		return 0, err
	}

	key := videoMetadataKey(videoID)
	response, err := es.etcdClient.Txn(ctx).
		If(
			clientv3.Compare(
				clientv3.Version(key), "=", 0,
			),
		).
		Then(
			clientv3.OpPut(key, string(value)),
		).
		Commit()

	if err != nil {
		return 0, err
	}

	if !response.Succeeded {
		return 0, ErrVideoExists
	}

	return response.Header.Revision, nil
}

func (es *EtcdVideoMetadataService) CompleteUpload(ctx context.Context, videoID string, revision int64) error {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()

	metadata := VideoMetadata{
		Id:         videoID,
		UploadedAt: time.Now(),
		Status:     VideoReady,
	}

	value, err := json.Marshal(metadata)
	if err != nil {
		return err
	}

	key := videoMetadataKey(videoID)
	response, err := es.etcdClient.Txn(ctx).
		If(
			clientv3.Compare(
				clientv3.ModRevision(key),
				"=",
				revision,
			),
		).
		Then(
			clientv3.OpPut(key, string(value)),
		).
		Commit()

	if err != nil {
		return err
	}

	if !response.Succeeded {
		return errUploadReservationChanged
	}

	return nil
}

func (es *EtcdVideoMetadataService) FailUpload(ctx context.Context, videoID string, revision int64) error {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	metadata := VideoMetadata{
		Id:     videoID,
		Status: VideoFailed,
	}

	value, err := json.Marshal(metadata)
	if err != nil {
		return err
	}

	key := videoMetadataKey(videoID)
	response, err := es.etcdClient.Txn(ctx).
		If(
			clientv3.Compare(
				clientv3.ModRevision(key),
				"=",
				revision,
			),
		).
		Then(
			clientv3.OpPut(key, string(value)),
		).
		Commit()

	if err != nil {
		return err
	}

	if !response.Succeeded {
		return errUploadReservationChanged
	}

	return nil
}

func (es *EtcdVideoMetadataService) List(ctx context.Context) ([]VideoMetadata, error) {
	ctx, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	res, err := es.etcdClient.Get(ctx, videoMetadataPrefix, clientv3.WithPrefix())

	if err != nil {
		fmt.Printf("Create Error: %v\n", err)
		return nil, err
	}

	var results []VideoMetadata

	for _, kv := range res.Kvs {
		var metadata VideoMetadata
		err = json.Unmarshal(kv.Value, &metadata)

		if err != nil {
			return nil, fmt.Errorf("failed to parse metadata for %s: %w", kv.Key, err)
		}

		if metadata.Status != VideoReady && metadata.Status != "" {
			continue
		}

		results = append(results, metadata)
	}
	return results, nil
}
