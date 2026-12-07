package repository

import (
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

func (c *gatewayCache) GetSharedPrefixSession(ctx context.Context, scope string) (string, error) {
	value, err := c.rdb.Get(ctx, "openai:prefix-session:"+scope).Result()
	if errors.Is(err, redis.Nil) {
		return "", nil
	}
	return value, err
}

func (c *gatewayCache) ClaimSharedPrefixSession(ctx context.Context, scope, route string, ttl time.Duration) (string, error) {
	return bindSharedPrefixSession.Run(ctx, c.rdb, []string{"openai:prefix-session:" + scope}, route, ttl.Milliseconds()).Text()
}

var bindSharedPrefixSession = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if current == false then
  redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
  return ARGV[1]
elseif current == ARGV[1] then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return current
`)
