package web

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const redisTimeout = 500 * time.Millisecond

type CachedContentService struct {
	next   VideoContentService
	client *redis.Client
	ttl    time.Duration

	hits   atomic.Uint64
	misses atomic.Uint64
	errors atomic.Uint64
}

type CacheStats struct {
	Hits    uint64  `json:"hits"`
	Misses  uint64  `json:"misses"`
	Errors  uint64  `json:"errors"`
	HitRate float64 `json:"hit_rate"`
}

func NewCachedContentService(
	next VideoContentService,
	client *redis.Client,
	ttl time.Duration,
) *CachedContentService {
	return &CachedContentService{
		next:   next,
		client: client,
		ttl:    ttl,
	}
}

func segmentCachePrefix(videoID string) string {
	return "segment:v2:" + base64.RawURLEncoding.EncodeToString([]byte(videoID)) + ":"
}

func segmentCacheKey(videoID, filename string) string {
	return segmentCachePrefix(videoID) + base64.RawURLEncoding.EncodeToString([]byte(filename))
}

func (c *CachedContentService) Read(ctx context.Context, videoID, filename string) ([]byte, error) {
	// Keep the first version simple: cache only DASH segments.
	if !strings.HasSuffix(filename, ".m4s") {
		return c.next.Read(ctx, videoID, filename)
	}

	key := segmentCacheKey(videoID, filename)

	redisCtx, cancel := context.WithTimeout(ctx, redisTimeout)
	data, err := c.client.Get(redisCtx, key).Bytes()
	cancel()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	switch {
	case err == nil:
		c.hits.Add(1)
		return data, nil

	case err == redis.Nil:
		c.misses.Add(1)

	default:
		// Redis errors should not prevent video playback.
		c.errors.Add(1)
	}

	data, err = c.next.Read(ctx, videoID, filename)
	if err != nil {
		return nil, err
	}

	if len(data) == 0 {
		return nil, status.Error(codes.DataLoss, "storage returned empty segment")
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// A cache write failure should not fail a successful storage read.
	redisCtx, cancel = context.WithTimeout(ctx, redisTimeout)
	err = c.client.Set(redisCtx, key, data, c.ttl).Err()
	cancel()
	if err != nil {
		c.errors.Add(1)
	}

	return data, nil
}

func (c *CachedContentService) Write(ctx context.Context, videoID, filename string, data []byte) error {
	count, err := c.WriteBatch(ctx, []ContentFile{
		{VideoID: videoID, Filename: filename, Data: data},
	})

	if err == nil && count != 1 {
		return fmt.Errorf("wrote %d of 1 file", count)
	}

	return err
}

func (c *CachedContentService) invalidateSegments(ctx context.Context, files []ContentFile) error {
	keys := make([]string, 0, len(files))

	for _, file := range files {
		if strings.HasSuffix(file.Filename, ".m4s") {
			keys = append(keys, segmentCacheKey(file.VideoID, file.Filename))
		}
	}

	if len(keys) == 0 {
		return nil
	}

	redisCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), redisTimeout)
	defer cancel()

	return c.client.Del(redisCtx, keys...).Err()
}

func (c *CachedContentService) WriteBatch(ctx context.Context, files []ContentFile) (int, error) {
	count, err := c.next.WriteBatch(ctx, files)

	if cacheErr := c.invalidateSegments(ctx, files); cacheErr != nil {
		c.errors.Add(1)
		log.Printf("Cache invalidation failed: %v", cacheErr)
	}

	return count, err
}

func (c *CachedContentService) Stats() CacheStats {
	hits := c.hits.Load()
	misses := c.misses.Load()
	total := hits + misses

	var hitRate float64
	if total > 0 {
		hitRate = float64(hits) / float64(total)
	}

	return CacheStats{
		Hits:    hits,
		Misses:  misses,
		Errors:  c.errors.Load(),
		HitRate: hitRate,
	}
}

func (c *CachedContentService) invalidateVideo(ctx context.Context, videoID string) error {
	redisCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()

	pattern := segmentCachePrefix(videoID) + "*"
	var cursor uint64

	for {
		keys, nextCursor, err := c.client.Scan(redisCtx, cursor, pattern, 100).Result()
		if err != nil {
			return err
		}

		if len(keys) > 0 {
			if err := c.client.Del(redisCtx, keys...).Err(); err != nil {
				return err
			}
		}

		cursor = nextCursor

		if cursor == 0 {
			break
		}
	}

	return nil
}

func (c *CachedContentService) DeleteVideo(ctx context.Context, videoID string) error {
	storageErr := c.next.DeleteVideo(ctx, videoID)
	cacheErr := c.invalidateVideo(ctx, videoID)

	if cacheErr != nil {
		c.errors.Add(1)
		log.Printf("Video cache invalidation failed: %v", cacheErr)
	}

	return errors.Join(storageErr, cacheErr)
}
