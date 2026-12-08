package repository

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

const (
	legacyOpenAISnapshotRefreshAfter  = 3 * time.Second
	legacyOpenAISnapshotHardAge       = 30 * time.Second
	legacyOpenAISnapshotRefillTimeout = 12 * time.Second
	legacyOpenAISnapshotMaxRefills    = 2
	legacyOpenAISnapshotMaxBuckets    = 8
	legacyOpenAISnapshotMaxAccounts   = 65536
	legacyOpenAISnapshotMGetPipeline  = 8
	// Estimate the cache weight using decoded-object overhead and the wire
	// payload as a proxy for variable-length maps and strings.
	legacyOpenAISnapshotAccountWeight = 1024
	legacyOpenAISnapshotMaxWeight     = 192 << 20
)

type legacyOpenAISnapshotVersion struct {
	active string
	epoch  string
}

type legacyOpenAISnapshotEntry struct {
	version       legacyOpenAISnapshotVersion
	snapshot      service.LegacyOpenAIAccountSnapshot
	weight        int64
	startedAt     time.Time
	freshUntil    time.Time
	nextRefreshAt time.Time
	expiresAt     time.Time
}

type legacyOpenAISnapshotCache struct {
	mu      sync.Mutex
	entries map[service.SchedulerBucket]legacyOpenAISnapshotEntry
	weight  int64
	flights singleflight.Group
	refills chan struct{}
}

func (c *legacyOpenAISnapshotCache) get(bucket service.SchedulerBucket, version legacyOpenAISnapshotVersion) (legacyOpenAISnapshotEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[bucket]
	if !ok || entry.version != version || !time.Now().Before(entry.expiresAt) {
		return legacyOpenAISnapshotEntry{}, false
	}
	return entry, true
}

// Reserve one asynchronous attempt for a stale matching entry. A slow or
// failing refresh must not attach a channel to the shared flight on every hit.
func (c *legacyOpenAISnapshotCache) reserveRefresh(bucket service.SchedulerBucket, observed legacyOpenAISnapshotEntry, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[bucket]
	if !ok || entry.version != observed.version || !entry.startedAt.Equal(observed.startedAt) ||
		now.Before(entry.freshUntil) || now.Before(entry.nextRefreshAt) || !now.Before(entry.expiresAt) {
		return false
	}
	entry.nextRefreshAt = now.Add(legacyOpenAISnapshotRefreshAfter)
	c.entries[bucket] = entry
	return true
}

func (c *legacyOpenAISnapshotCache) put(bucket service.SchedulerBucket, entry legacyOpenAISnapshotEntry) {
	if entry.snapshot.Len() > legacyOpenAISnapshotMaxAccounts || entry.weight > legacyOpenAISnapshotMaxWeight {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	if existing, ok := c.entries[bucket]; ok && existing.startedAt.After(entry.startedAt) {
		return
	}
	if c.entries == nil {
		c.entries = make(map[service.SchedulerBucket]legacyOpenAISnapshotEntry)
	}
	now := time.Now()
	for existingBucket, existing := range c.entries {
		if existingBucket == bucket || !now.Before(existing.expiresAt) {
			delete(c.entries, existingBucket)
			c.weight -= existing.weight
		}
	}
	for len(c.entries) >= legacyOpenAISnapshotMaxBuckets || c.weight+entry.weight > legacyOpenAISnapshotMaxWeight {
		var oldestBucket service.SchedulerBucket
		var oldest legacyOpenAISnapshotEntry
		for existingBucket, existing := range c.entries {
			if oldest.expiresAt.IsZero() || existing.expiresAt.Before(oldest.expiresAt) {
				oldestBucket, oldest = existingBucket, existing
			}
		}
		delete(c.entries, oldestBucket)
		c.weight -= oldest.weight
	}
	c.entries[bucket] = entry
	c.weight += entry.weight
}

func (c *schedulerCache) legacyOpenAISnapshotVersion(ctx context.Context, bucket service.SchedulerBucket) (legacyOpenAISnapshotVersion, error) {
	// Always consult shared Redis before serving a local hit. The snapshot
	// publish or retirement transaction switches these keys together.
	values, err := c.rdb.MGet(ctx,
		schedulerBucketKey(schedulerReadyPrefix, bucket),
		schedulerBucketKey(schedulerActivePrefix, bucket),
		schedulerBucketKey(schedulerEpochPrefix, bucket),
	).Result()
	if err != nil {
		return legacyOpenAISnapshotVersion{}, err
	}
	if values[0] != "1" {
		return legacyOpenAISnapshotVersion{}, nil
	}
	active, _ := values[1].(string)
	epoch, _ := values[2].(string)
	return legacyOpenAISnapshotVersion{active: active, epoch: epoch}, nil
}

// GetLegacyOpenAIAccountSnapshot refreshes account metadata and LastUsedAt in
// the background while the exact same version remains active in Redis. A new
// version, cold start, or hard expiry waits for the coalesced refill.
func (c *schedulerCache) GetLegacyOpenAIAccountSnapshot(ctx context.Context, bucket service.SchedulerBucket) (service.LegacyOpenAIAccountSnapshot, bool, error) {
	var empty service.LegacyOpenAIAccountSnapshot
	if bucket.Platform != service.PlatformOpenAI || bucket.Mode != service.SchedulerModeSingle {
		return empty, false, nil
	}
	version, err := c.legacyOpenAISnapshotVersion(ctx, bucket)
	if err != nil {
		return empty, false, fmt.Errorf("scheduler snapshot version: %w", err)
	}
	if version.active == "" {
		return empty, false, nil
	}
	if err := ctx.Err(); err != nil {
		return empty, false, fmt.Errorf("scheduler snapshot version: %w", err)
	}

	local := &c.legacyOpenAISnapshots
	if entry, ok := local.get(bucket, version); ok {
		now := time.Now()
		if now.Before(entry.expiresAt) {
			if local.reserveRefresh(bucket, entry, now) {
				c.refillLegacyOpenAIAccountSnapshot(bucket, version)
			}
			return entry.snapshot, true, nil
		}
	}

	result := c.refillLegacyOpenAIAccountSnapshot(bucket, version)
	select {
	case <-ctx.Done():
		return empty, false, fmt.Errorf("scheduler snapshot wait for refill: %w", ctx.Err())
	case loaded := <-result:
		if err := ctx.Err(); err != nil {
			return empty, false, fmt.Errorf("scheduler snapshot wait for refill: %w", err)
		}
		if loaded.Err != nil {
			return empty, false, loaded.Err
		}
		snapshot := loaded.Val.(service.LegacyOpenAIAccountSnapshot)
		return snapshot, snapshot.Len() > 0, nil
	}
}

func (c *schedulerCache) refillLegacyOpenAIAccountSnapshot(bucket service.SchedulerBucket, version legacyOpenAISnapshotVersion) <-chan singleflight.Result {
	local := &c.legacyOpenAISnapshots
	key := bucket.String() + "\x00" + version.active + "\x00" + version.epoch
	return local.flights.DoChan(key, func() (_ any, refillErr error) {
		if entry, ok := local.get(bucket, version); ok && time.Now().Before(entry.freshUntil) {
			return entry.snapshot, nil
		}
		var empty service.LegacyOpenAIAccountSnapshot
		defer func() {
			if refillErr != nil {
				slog.Warn("legacy_openai_snapshot_refill_failed",
					"bucket", bucket.String(), "active_version", version.active, "error", refillErr)
			}
		}()
		// A canceled caller must not cancel the joined refill. Bound the
		// lifetime of the Redis read independently of all waiters.
		readCtx, cancel := context.WithTimeout(context.Background(), legacyOpenAISnapshotRefillTimeout)
		defer cancel()
		select {
		case local.refills <- struct{}{}:
			defer func() { <-local.refills }()
		case <-readCtx.Done():
			return empty, fmt.Errorf("scheduler snapshot refill slot: %w", readCtx.Err())
		}

		startedAt := time.Now()
		accounts, wireBytes, hit, err := c.readSnapshotVersion(readCtx, bucket, version.active, c.mgetLegacySnapshotChunked)
		if err != nil || !hit {
			return empty, err
		}
		if err := readCtx.Err(); err != nil {
			return empty, fmt.Errorf("scheduler snapshot refill deadline: %w", err)
		}
		for _, account := range accounts {
			if account.Platform != service.PlatformOpenAI {
				// An inconsistent bucket must use the established list path.
				// Its other platforms may mutate nested metadata during filtering.
				return empty, nil
			}
		}
		snapshot := service.NewLegacyOpenAIAccountSnapshot(accounts)
		finishedAt := time.Now()
		local.put(bucket, legacyOpenAISnapshotEntry{
			version:    version,
			snapshot:   snapshot,
			weight:     int64(snapshot.Len())*legacyOpenAISnapshotAccountWeight + 2*wireBytes,
			startedAt:  startedAt,
			freshUntil: finishedAt.Add(legacyOpenAISnapshotRefreshAfter),
			expiresAt:  startedAt.Add(legacyOpenAISnapshotHardAge),
		})
		return snapshot, nil
	})
}

func (c *schedulerCache) mgetLegacySnapshotChunked(ctx context.Context, keys []string) ([]any, error) {
	chunkSize := c.mgetChunkSize
	if chunkSize <= 0 {
		chunkSize = defaultSchedulerSnapshotMGetChunkSize
	}
	// Bound the number of keys in each Redis network round trip even when
	// an existing deployment has raised its normal MGET chunk size.
	chunkSize = min(chunkSize, defaultSchedulerSnapshotMGetChunkSize)
	values := make([]any, 0, len(keys))
	for start := 0; start < len(keys); {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pipe := c.rdb.Pipeline()
		var chunks [legacyOpenAISnapshotMGetPipeline]*redis.SliceCmd
		n := 0
		for start < len(keys) && n < len(chunks) {
			end := min(start+chunkSize, len(keys))
			chunks[n] = pipe.MGet(ctx, keys[start:end]...)
			n++
			start = end
		}
		if _, err := pipe.Exec(ctx); err != nil {
			return nil, err
		}
		for _, chunk := range chunks[:n] {
			values = append(values, chunk.Val()...)
		}
	}
	return values, nil
}
