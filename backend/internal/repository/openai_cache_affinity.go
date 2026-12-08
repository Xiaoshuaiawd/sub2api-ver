package repository

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// openAISchedulerGuardSoftCooldownKey holds accounts that recently produced a
// slow first output. It steers new sessions away from the account but never
// evicts a session that is already bound to it: the bound session's prompt
// cache lives on that account, and moving it would pay a full cold prefill.
const openAISchedulerGuardSoftCooldownKey = "{openai:scheduler-guard}:new-session-cooldown"

// openAISchedulerGuardSoftCooldownMs is how long a slow first output keeps an
// account out of new-session placement.
const openAISchedulerGuardSoftCooldownMs = 600000

// A first output settles a recovery probe, slow or not: the account answered, so
// it leaves the hard (error) cooldown. Slowness alone only adds the soft mark.
// Timeouts have their own script because they are not an answer.
var observeOpenAISchedulerGuardLatency = redis.NewScript(`redis.replicate_commands()` + schedulerGuardRedisTime + `
local owner = redis.call('GET', KEYS[2])
if owner and owner == ARGV[2] then
  redis.call('ZREM', KEYS[1], ARGV[1])
  redis.call('DEL', KEYS[2])
end
if ARGV[3] == '1' then
  redis.call('ZADD', KEYS[3], now + tonumber(ARGV[4]), ARGV[1])
end
return 1
`)

// ObserveOpenAISchedulerGuardLatency records the first real output of a request.
// A slow output only marks the account for new-session placement; it never
// raises a hard cooldown, which is reserved for upstream errors.
func (c *concurrencyCache) ObserveOpenAISchedulerGuardLatency(ctx context.Context, accountID int64, owner string, slow bool) error {
	flag := 0
	if slow {
		flag = 1
	}
	keys := []string{openAISchedulerGuardCooldownKey, openAISchedulerGuardLeaseKey(accountID), openAISchedulerGuardSoftCooldownKey}
	return observeOpenAISchedulerGuardLatency.Run(ctx, c.rdb, keys, accountID, owner, flag, openAISchedulerGuardSoftCooldownMs).Err()
}

// A request that produced no output before its deadline did not answer, so it
// must not settle a recovery probe: a probe that timed out leaves the account
// cooling for another full period. Any other timeout only marks the account for
// new-session placement and leaves another request's probe untouched.
var observeOpenAISchedulerGuardTimeout = redis.NewScript(`redis.replicate_commands()` + schedulerGuardRedisTime + `
local owner = redis.call('GET', KEYS[2])
if owner and owner == ARGV[2] then
  local deadline = tonumber(redis.call('ZSCORE', KEYS[1], ARGV[1]) or '0')
  redis.call('ZADD', KEYS[1], math.max(deadline, now + tonumber(ARGV[4])), ARGV[1])
  redis.call('DEL', KEYS[2])
end
redis.call('ZADD', KEYS[3], now + tonumber(ARGV[3]), ARGV[1])
return 1
`)

// ObserveOpenAISchedulerGuardTimeout records a request that timed out without any
// output. cooldown is the hard cooldown re-armed when the request was the
// account's recovery probe.
func (c *concurrencyCache) ObserveOpenAISchedulerGuardTimeout(ctx context.Context, accountID int64, owner string, cooldown time.Duration) error {
	keys := []string{openAISchedulerGuardCooldownKey, openAISchedulerGuardLeaseKey(accountID), openAISchedulerGuardSoftCooldownKey}
	return observeOpenAISchedulerGuardTimeout.Run(ctx, c.rdb, keys, accountID, owner, openAISchedulerGuardSoftCooldownMs, cooldown.Milliseconds()).Err()
}

// Hard cooldown deadlines and soft slow-output marks, merged per account so a
// single exclusion list covers both for new-session placement.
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

// OpenAISchedulerGuardNewSessionAccounts lists the accounts a new session should
// avoid: hard cooldowns plus slow-output marks.
func (c *concurrencyCache) OpenAISchedulerGuardNewSessionAccounts(ctx context.Context) (cooling, recovering []int64, err error) {
	values, err := openAISchedulerGuardNewSessionAccounts.Run(ctx, c.rdb,
		[]string{openAISchedulerGuardCooldownKey, openAISchedulerGuardSoftCooldownKey}).StringSlice()
	if err != nil {
		return nil, nil, err
	}
	return parseOpenAISchedulerGuardAccounts(values)
}
