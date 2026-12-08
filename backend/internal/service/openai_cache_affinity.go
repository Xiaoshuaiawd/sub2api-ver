package service

import (
	"context"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"go.uber.org/zap"
)

const openAIWarmAccountWait = 1500 * time.Millisecond

func rememberOpenAIWarmAccount(ctx context.Context, accountID int64) {
	if state := openAISchedulerStickyWritebackFromContext(ctx); state != nil {
		state.warmAccountID.Store(accountID)
	}
}

// Short contention should not discard a warm prompt prefix. This uses the
// existing atomic slot acquisition and returns to normal pool selection after
// a shared 1.5s polling budget. Redis I/O retains its configured socket timeout
// during network faults. Hard cooldowns are rechecked by terminal admission.
func (s *OpenAIGatewayService) tryAcquireOpenAIWarmAccountSlot(ctx context.Context, accountID int64, limit int) (result *AcquireResult, err error) {
	defer func() {
		if ctx.Err() != nil {
			if result != nil && result.Acquired && result.ReleaseFunc != nil {
				result.ReleaseFunc()
			}
			result, err = nil, ctx.Err()
		}
	}()
	result, err = s.tryAcquireAccountSlot(ctx, accountID, limit)
	if err != nil || result != nil && result.Acquired || !s.preserveOpenAICacheAffinity(ctx) {
		return result, err
	}
	start := time.Now()
	state := openAISchedulerStickyWritebackFromContext(ctx)
	state.warmWaitUntil.CompareAndSwap(0, start.Add(openAIWarmAccountWait).UnixNano())
	deadline := time.Unix(0, state.warmWaitUntil.Load())
	if !deadline.After(start) {
		return result, nil
	}
	waitCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	ticker := time.NewTicker(75 * time.Millisecond)
	defer ticker.Stop()
	defer func() {
		logger.FromContext(ctx).Info("openai.prompt_cache_trace_affinity_wait", zap.Int64("account_id", accountID),
			zap.Int64("wait_ms", time.Since(start).Milliseconds()), zap.Bool("acquired", result != nil && result.Acquired))
	}()
	for {
		select {
		case <-waitCtx.Done():
			return &AcquireResult{}, nil
		case <-ticker.C:
			if waitCtx.Err() != nil {
				return &AcquireResult{}, nil
			}
			result, err = s.tryAcquireAccountSlot(waitCtx, accountID, limit)
			if waitCtx.Err() != nil && (result == nil || !result.Acquired) {
				return &AcquireResult{}, nil
			}
			if err != nil || result != nil && result.Acquired {
				return result, err
			}
		}
	}
}
