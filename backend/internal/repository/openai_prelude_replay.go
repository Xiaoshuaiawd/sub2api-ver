package repository

import (
	"context"
	"time"
)

const openAIPreludeReplayPrefix = "openai:prelude-replay:"

func (c *gatewayCache) RememberResponsesPreludeText(ctx context.Context, scope, originalHash, paddedHash string, ttl time.Duration) error {
	pipe := c.rdb.TxPipeline()
	key := openAIPreludeReplayPrefix + scope
	pipe.SAdd(ctx, key, "original:"+originalHash)
	if paddedHash != "" {
		pipe.SAdd(ctx, key, "padded:"+paddedHash)
	}
	pipe.Expire(ctx, key, ttl)
	_, err := pipe.Exec(ctx)
	return err
}

func (c *gatewayCache) MatchResponsesPreludeText(ctx context.Context, scope string, hashes []string) ([]bool, error) {
	if len(hashes) == 0 {
		return nil, nil
	}
	members := make([]interface{}, 0, len(hashes)*2)
	for _, hash := range hashes {
		members = append(members, "original:"+hash, "padded:"+hash)
	}
	matched, err := c.rdb.SMIsMember(ctx, openAIPreludeReplayPrefix+scope, members...).Result()
	if err != nil {
		return nil, err
	}
	result := make([]bool, len(hashes))
	for index := range result {
		result[index] = !matched[index*2] && matched[index*2+1]
	}
	return result, nil
}
