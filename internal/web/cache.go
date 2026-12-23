package web

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/redis/go-redis/v9"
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

func (c *CachedContentService) Read(ctx context.Context, videoID, filename string) ([]byte, error) {
	// Keep the first version simple: cache only DASH segments.
	if !strings.HasSuffix(filename, ".m4s") {
		return c.next.Read(ctx, videoID, filename)
	}

	key := "segment:" + videoID + ":" + filename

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

	// A cache write failure should not fail a successful storage read.
	redisCtx, cancel = context.WithTimeout(ctx, redisTimeout)
	err = c.client.Set(redisCtx, key, data, c.ttl).Err()
	cancel()
	if err != nil {
		c.errors.Add(1)
	}

	return data, nil
}

func (c *CachedContentService) Write(
	ctx context.Context,
	videoID,
	filename string,
	data []byte,
) error {
	return c.next.Write(ctx, videoID, filename, data)
}

func (c *CachedContentService) WriteBatch(ctx context.Context, files []ContentFile) (int, error) {
	return c.next.WriteBatch(ctx, files)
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

func (c *CachedContentService) DeleteVideo(ctx context.Context, videoID string) error {
    return c.next.DeleteVideo(ctx, videoID)
}
