package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const apiKeyScheduleMetricTTL = 7 * time.Minute

const apiKeyScheduleMetricMergeScript = `
if redis.call('HSETNX', KEYS[1], 'batch:' .. ARGV[1], 1) == 0 then
  return 0
end
local fields = {'s','ok','err','429','timeout','t0','t1','t2','t3','t4','t5','t6','t7','t8','t9'}
for i = 1, #fields do
  local amount = tonumber(ARGV[i + 1])
  if amount > 0 then redis.call('HINCRBY', KEYS[1], fields[i], amount) end
end
redis.call('EXPIRE', KEYS[1], tonumber(ARGV[17]))
return 1
`

func apiKeyScheduleMetricRedisKey(identity service.APIKeyScheduleMetricIdentity, epoch int64) string {
	digest := sha256.Sum256([]byte(identity.Model + "\x00" + identity.Endpoint))
	return fmt.Sprintf("openai:apikey:schedule:v1:{%d}:%x:%d", identity.AccountID, digest[:8], epoch)
}

func (c *tempUnschedCache) AddAPIKeyScheduleMetricDeltas(ctx context.Context, deltas []service.APIKeyScheduleMetricDelta) error {
	if len(deltas) == 0 {
		return nil
	}
	pipe := c.rdb.Pipeline()
	for _, delta := range deltas {
		if delta.AccountID <= 0 || delta.Samples <= 0 {
			continue
		}
		if delta.BatchID == "" {
			return fmt.Errorf("调度指标批次 ID 不能为空")
		}
		identity := service.APIKeyScheduleMetricIdentity{AccountID: delta.AccountID, Model: delta.Model, Endpoint: delta.Endpoint}
		key := apiKeyScheduleMetricRedisKey(identity, delta.Epoch)
		args := []any{delta.BatchID, delta.Samples, delta.Successes, delta.Failures, delta.RateLimited, delta.Timeouts}
		for _, count := range delta.TTFTHistogram {
			args = append(args, count)
		}
		args = append(args, int(apiKeyScheduleMetricTTL.Seconds()))
		pipe.Eval(ctx, apiKeyScheduleMetricMergeScript, []string{key}, args...)
	}
	_, err := pipe.Exec(ctx)
	return err
}

func (c *tempUnschedCache) ReadAPIKeyScheduleHealth(ctx context.Context, identities []service.APIKeyScheduleMetricIdentity, now time.Time) (map[service.APIKeyScheduleMetricIdentity]service.APIKeyScheduleHealth, error) {
	result := make(map[service.APIKeyScheduleMetricIdentity]service.APIKeyScheduleHealth, len(identities))
	if len(identities) == 0 {
		return result, nil
	}
	if len(identities) > 64 {
		identities = identities[:64]
	}
	type pendingRead struct {
		identity service.APIKeyScheduleMetricIdentity
		epoch    int64
		command  *redis.MapStringStringCmd
	}
	pipe := c.rdb.Pipeline()
	reads := make([]pendingRead, 0, len(identities)*10)
	currentEpoch := now.Unix() / 30
	for _, identity := range identities {
		if identity.AccountID <= 0 {
			continue
		}
		for offset := int64(0); offset < 10; offset++ {
			epoch := currentEpoch - offset
			reads = append(reads, pendingRead{
				identity: identity, epoch: epoch,
				command: pipe.HGetAll(ctx, apiKeyScheduleMetricRedisKey(identity, epoch)),
			})
		}
	}
	if _, err := pipe.Exec(ctx); err != nil {
		return nil, err
	}
	deltasByIdentity := make(map[service.APIKeyScheduleMetricIdentity][]service.APIKeyScheduleMetricDelta, len(identities))
	for _, read := range reads {
		fields, err := read.command.Result()
		if err != nil || len(fields) == 0 {
			continue
		}
		get := func(field string) int {
			value, _ := strconv.Atoi(fields[field])
			return value
		}
		delta := service.APIKeyScheduleMetricDelta{
			AccountID: read.identity.AccountID, Model: read.identity.Model, Endpoint: read.identity.Endpoint,
			Epoch: read.epoch, Samples: get("s"), Successes: get("ok"), Failures: get("err"),
			RateLimited: get("429"), Timeouts: get("timeout"),
		}
		for i := range delta.TTFTHistogram {
			delta.TTFTHistogram[i] = get("t" + strconv.Itoa(i))
		}
		deltasByIdentity[read.identity] = append(deltasByIdentity[read.identity], delta)
	}
	for identity, deltas := range deltasByIdentity {
		result[identity] = service.BuildAPIKeyScheduleHealthFromDeltas(deltas, now)
	}
	return result, nil
}
