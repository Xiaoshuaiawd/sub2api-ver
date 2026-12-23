package repository

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const intelligenceLLMRedisPrefix = "sub2api:iqllm:v1:"

var intelligenceLLMUnlockScript = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0
`)

type intelligenceLLMSharedCache struct {
	rdb *redis.Client
}

func NewIntelligenceLLMSharedCache(rdb *redis.Client) service.IntelligenceLLMSharedCache {
	return &intelligenceLLMSharedCache{rdb: rdb}
}

func (c *intelligenceLLMSharedCache) resultKey(key string) string {
	return intelligenceLLMRedisPrefix + "result:" + key
}

func (c *intelligenceLLMSharedCache) lockKey(key string) string {
	return intelligenceLLMRedisPrefix + "lock:" + key
}

func (c *intelligenceLLMSharedCache) GetIntelligenceLLMResult(ctx context.Context, key string) (*service.IntelligenceLLMResult, bool, error) {
	key = strings.TrimSpace(key)
	if c == nil || c.rdb == nil || key == "" {
		return nil, false, nil
	}
	raw, err := c.rdb.Get(ctx, c.resultKey(key)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var result service.IntelligenceLLMResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, false, err
	}
	return &result, true, nil
}

func (c *intelligenceLLMSharedCache) SetIntelligenceLLMResult(ctx context.Context, key string, result service.IntelligenceLLMResult, ttl time.Duration) error {
	key = strings.TrimSpace(key)
	if c == nil || c.rdb == nil || key == "" || ttl <= 0 {
		return nil
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return c.rdb.Set(ctx, c.resultKey(key), raw, ttl).Err()
}

func (c *intelligenceLLMSharedCache) AcquireIntelligenceLLMLock(ctx context.Context, key string, ttl time.Duration) (string, bool, error) {
	key = strings.TrimSpace(key)
	if c == nil || c.rdb == nil || key == "" {
		return "", true, nil
	}
	if ttl <= 0 {
		ttl = 10 * time.Second
	}
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", false, err
	}
	token := hex.EncodeToString(buf[:])
	ok, err := c.rdb.SetNX(ctx, c.lockKey(key), token, ttl).Result()
	if err != nil {
		return "", false, err
	}
	if !ok {
		return "", false, nil
	}
	return token, true, nil
}

func (c *intelligenceLLMSharedCache) ReleaseIntelligenceLLMLock(ctx context.Context, key, token string) error {
	key = strings.TrimSpace(key)
	if c == nil || c.rdb == nil || key == "" || token == "" {
		return nil
	}
	return intelligenceLLMUnlockScript.Run(ctx, c.rdb, []string{c.lockKey(key)}, token).Err()
}
