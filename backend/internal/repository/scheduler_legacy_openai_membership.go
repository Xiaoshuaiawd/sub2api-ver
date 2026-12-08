package repository

import (
	"context"
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

// The active snapshot is read and checked together on the same Redis instance
// used by snapshot publication. A missing/retired snapshot follows the normal
// fallback. This is membership only and never grants an account slot.
var legacyOpenAIStickyMembershipScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= '1' then return 0 end
local version = redis.call('GET', KEYS[2])
if not version then return 0 end
if redis.call('ZSCORE', ARGV[1] .. version, ARGV[2]) then return 1 end
return 0
`)

func (c *schedulerCache) HasLegacyOpenAIStickyMember(ctx context.Context, bucket service.SchedulerBucket, accountID int64) (bool, error) {
	if bucket.Platform != service.PlatformOpenAI || bucket.Mode != service.SchedulerModeSingle || accountID <= 0 {
		return false, nil
	}
	score, err := legacyOpenAIStickyMembershipScript.Run(ctx, c.rdb, []string{
		schedulerBucketKey(schedulerReadyPrefix, bucket),
		schedulerBucketKey(schedulerActivePrefix, bucket),
	}, schedulerSnapshotKey(bucket, ""), strconv.FormatInt(accountID, 10)).Int()
	return score == 1, err
}
