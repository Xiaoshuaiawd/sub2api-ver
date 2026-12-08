package repository

import (
	"context"
	"strconv"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const openAISchedulerGuardSoftCooldownKey = "{openai:scheduler-guard}:new-session-cooldown"

var observeOpenAISchedulerGuardLatency = redis.NewScript(`redis.replicate_commands()` + schedulerGuardRedisTime + `
local slow = ARGV[3] == '1'
local owner = redis.call('GET', KEYS[2])
if not slow then
  if owner and owner == ARGV[2] then
    redis.call('ZREM', KEYS[1], ARGV[1])
    redis.call('DEL', KEYS[2])
  end
  return 0
end
redis.call('ZADD', KEYS[3], now + 600000, ARGV[1])
redis.call('ZREMRANGEBYSCORE', KEYS[4], '-inf', now - 300000)
redis.call('ZADD', KEYS[4], now, ARGV[2])
redis.call('PEXPIRE', KEYS[4], 300000)
if redis.call('ZCARD', KEYS[4]) >= 3 or (owner and owner == ARGV[2]) then
  local deadline = tonumber(redis.call('ZSCORE', KEYS[1], ARGV[1]) or '0')
  redis.call('ZADD', KEYS[1], math.max(deadline, now + 600000), ARGV[1])
  redis.call('DEL', KEYS[2], KEYS[4])
  return 1
end
return 0
`)

func (c *concurrencyCache) ObserveOpenAISchedulerGuardLatency(ctx context.Context, accountID int64, owner string, slow bool) (bool, error) {
	if owner == "" {
		owner = uuid.NewString()
	}
	flag := 0
	if slow {
		flag = 1
	}
	keys := []string{openAISchedulerGuardCooldownKey, openAISchedulerGuardLeaseKey(accountID),
		openAISchedulerGuardSoftCooldownKey, "{openai:scheduler-guard}:slow-output:" + strconv.FormatInt(accountID, 10)}
	hard, err := observeOpenAISchedulerGuardLatency.Run(ctx, c.rdb, keys, accountID, owner, flag).Int()
	return hard == 1, err
}

var openAISchedulerGuardNewSessionAccounts = redis.NewScript(`redis.replicate_commands()` + schedulerGuardRedisTime + `
local deadlines = {}
local hard = redis.call('ZRANGE', KEYS[1], 0, -1, 'WITHSCORES')
for i = 1, #hard, 2 do deadlines[hard[i]] = tonumber(hard[i+1]) end
redis.call('ZREMRANGEBYSCORE', KEYS[2], '-inf', now)
local soft = redis.call('ZRANGE', KEYS[2], 0, -1, 'WITHSCORES')
for i = 1, #soft, 2 do
  deadlines[soft[i]] = math.max(deadlines[soft[i]] or 0, tonumber(soft[i+1]))
end
local result = {string.format('%.0f', now)}
for account, deadline in pairs(deadlines) do
  table.insert(result, account)
  table.insert(result, string.format('%.0f', deadline))
end
return result
`)

func (c *concurrencyCache) OpenAISchedulerGuardNewSessionAccounts(ctx context.Context) (cooling, recovering []int64, err error) {
	values, err := openAISchedulerGuardNewSessionAccounts.Run(ctx, c.rdb,
		[]string{openAISchedulerGuardCooldownKey, openAISchedulerGuardSoftCooldownKey}).StringSlice()
	if err != nil {
		return nil, nil, err
	}
	return parseOpenAISchedulerGuardAccounts(values)
}

var admitOpenAISchedulerGuardNewSessionAccount = redis.NewScript(`redis.replicate_commands()` + schedulerGuardRedisTime + `
local soft = tonumber(redis.call('ZSCORE', KEYS[3], ARGV[1]) or '0')
if soft > now then return 0 end
local deadline = redis.call('ZSCORE', KEYS[1], ARGV[1])
if not deadline then return 1 end
if tonumber(deadline) > now or ARGV[2] == '' then return 0 end
if redis.call('GET', KEYS[2]) == ARGV[2] then return 1 end
if redis.call('SET', KEYS[2], ARGV[2], 'NX', 'EX', 3600) then return 2 end
return 0
`)

func (c *concurrencyCache) AdmitOpenAISchedulerGuardNewSessionAccount(ctx context.Context, accountID int64, owner string) (allowed, claimed bool, err error) {
	result, err := admitOpenAISchedulerGuardNewSessionAccount.Run(ctx, c.rdb,
		[]string{openAISchedulerGuardCooldownKey, openAISchedulerGuardLeaseKey(accountID), openAISchedulerGuardSoftCooldownKey}, accountID, owner).Int()
	return result != 0, result == 2, err
}
