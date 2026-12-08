package repository

import (
	"context"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

const openAISchedulerGuardCooldownKey = "{openai:scheduler-guard}:cooldown"

func openAISchedulerGuardLeaseKey(accountID int64) string {
	return "{openai:scheduler-guard}:probe:" + strconv.FormatInt(accountID, 10)
}

const schedulerGuardRedisTime = `
	local clock = redis.call('TIME')
	local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
`

var openAISchedulerGuardAccounts = redis.NewScript(schedulerGuardRedisTime + `
	local accounts = redis.call('ZRANGE', KEYS[1], 0, -1, 'WITHSCORES')
	table.insert(accounts, 1, string.format('%.0f', now))
	return accounts
`)

var openAISchedulerGuardAccountAvailable = redis.NewScript(schedulerGuardRedisTime + `
	local deadline = redis.call('ZSCORE', KEYS[1], ARGV[1])
	if not deadline then return 1 end
	if tonumber(deadline) > now then return 0 end
	local owner = redis.call('GET', KEYS[2])
	if owner and owner ~= ARGV[2] then return 0 end
	return 1
`)

func (c *concurrencyCache) OpenAISchedulerGuardAccountAvailable(ctx context.Context, accountID int64, owner string) (bool, error) {
	keys := []string{openAISchedulerGuardCooldownKey, openAISchedulerGuardLeaseKey(accountID)}
	available, err := openAISchedulerGuardAccountAvailable.Run(ctx, c.rdb, keys, accountID, owner).Int()
	return available == 1, err
}

var admitOpenAISchedulerGuardAccount = redis.NewScript(`redis.replicate_commands()` + schedulerGuardRedisTime + `
	local deadline = redis.call('ZSCORE', KEYS[1], ARGV[1])
	if not deadline then return 1 end
	if tonumber(deadline) > now or ARGV[2] == '' then return 0 end
	if redis.call('GET', KEYS[2]) == ARGV[2] then return 1 end
	if redis.call('SET', KEYS[2], ARGV[2], 'NX', 'EX', 3600) then return 2 end
	return 0
`)

var observeOpenAISchedulerGuardOutput = redis.NewScript(`redis.replicate_commands()` + schedulerGuardRedisTime + `
	local duration = tonumber(ARGV[3])
	if duration > 0 then
		local deadline = redis.call('ZSCORE', KEYS[1], ARGV[1])
		if not deadline or tonumber(deadline) < now + duration then
			redis.call('ZADD', KEYS[1], now + duration, ARGV[1])
		end
		redis.call('DEL', KEYS[2])
	elseif ARGV[2] ~= '' and redis.call('GET', KEYS[2]) == ARGV[2] then
		redis.call('ZREM', KEYS[1], ARGV[1])
		redis.call('DEL', KEYS[2])
	end
	return 1
`)

var releaseOpenAISchedulerGuardProbe = redis.NewScript(`
	if redis.call('GET', KEYS[1]) == ARGV[1] then return redis.call('DEL', KEYS[1]) end
	return 0
`)

func (c *concurrencyCache) OpenAISchedulerGuardAccounts(ctx context.Context) (cooling, recovering []int64, err error) {
	values, err := openAISchedulerGuardAccounts.Run(ctx, c.rdb, []string{openAISchedulerGuardCooldownKey}).StringSlice()
	if err != nil {
		return nil, nil, err
	}
	return parseOpenAISchedulerGuardAccounts(values)
}

func parseOpenAISchedulerGuardAccounts(values []string) (cooling, recovering []int64, err error) {
	now, err := strconv.ParseInt(values[0], 10, 64)
	if err != nil {
		return nil, nil, err
	}
	for i := 1; i < len(values); i += 2 {
		accountID, idErr := strconv.ParseInt(values[i], 10, 64)
		deadline, deadlineErr := strconv.ParseInt(values[i+1], 10, 64)
		if idErr != nil || deadlineErr != nil {
			continue
		}
		if deadline > now {
			cooling = append(cooling, accountID)
		} else {
			recovering = append(recovering, accountID)
		}
	}
	return cooling, recovering, nil
}

// OpenAISchedulerGuardBusyProbes finds recovering accounts already being tested
// by another request. Admission still claims an available lease atomically.
func (c *concurrencyCache) OpenAISchedulerGuardBusyProbes(ctx context.Context, recovering []int64, owner string) ([]int64, error) {
	if len(recovering) == 0 {
		return nil, nil
	}
	keys := make([]string, len(recovering))
	for i, id := range recovering {
		keys[i] = openAISchedulerGuardLeaseKey(id)
	}
	leases, err := c.rdb.MGet(ctx, keys...).Result()
	if err != nil {
		return nil, err
	}
	var probing []int64
	for i, lease := range leases {
		if holder, ok := lease.(string); ok && holder != owner {
			probing = append(probing, recovering[i])
		}
	}
	return probing, nil
}

func (c *concurrencyCache) AdmitOpenAISchedulerGuardAccount(ctx context.Context, accountID int64, owner string) (bool, bool, error) {
	keys := []string{openAISchedulerGuardCooldownKey, openAISchedulerGuardLeaseKey(accountID)}
	result, err := admitOpenAISchedulerGuardAccount.Run(ctx, c.rdb, keys, accountID, owner).Int()
	return result != 0, result == 2, err
}

func (c *concurrencyCache) ObserveOpenAISchedulerGuardOutput(ctx context.Context, accountID int64, owner string, cooldown time.Duration) error {
	keys := []string{openAISchedulerGuardCooldownKey, openAISchedulerGuardLeaseKey(accountID)}
	return observeOpenAISchedulerGuardOutput.Run(ctx, c.rdb, keys, accountID, owner, cooldown.Milliseconds()).Err()
}

func (c *concurrencyCache) ReleaseOpenAISchedulerGuardProbe(ctx context.Context, accountID int64, owner string) error {
	return releaseOpenAISchedulerGuardProbe.Run(ctx, c.rdb, []string{openAISchedulerGuardLeaseKey(accountID)}, owner).Err()
}
