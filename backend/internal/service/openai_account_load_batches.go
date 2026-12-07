package service

import (
	"context"
	"encoding/binary"

	"github.com/cespare/xxhash/v2"
)

const (
	openAIGuardedLoadBatchSize     = 32
	openAIGuardedMaxLoadBatches    = 4
	openAIGuardedBatchSlotAttempts = 16
)

func (req OpenAIAccountScheduleRequest) canProbeAccountLoadBatches(ctx context.Context) bool {
	if req.RequireCompact || req.PreviousResponseID != "" || req.RequiredImageCapability != "" {
		return false
	}
	if _, imageSizeRouting := openAIImageSizeRoutingFromContext(ctx); imageSizeRouting {
		return false
	}
	switch req.RequiredCapability {
	case "", OpenAIEndpointCapabilityResponses, OpenAIEndpointCapabilityChatCompletions:
		return true
	default:
		return false
	}
}

func (s *defaultOpenAIAccountScheduler) tryGuardedAccountLoadBatches(
	ctx context.Context,
	req OpenAIAccountScheduleRequest,
	accounts []*Account,
	budget *openAISelectionProbeBudget,
) (*AccountSelectionResult, float64, error) {
	// Reserve the rest of the shared probe budget for the full pool.
	budget.limit = openAIGuardedBatchSlotAttempts
	defer budget.enableLimit()

	// Stable batch boundaries allow the short-lived Redis load cache to be
	// reused across requests. An account offset lets a short tail batch receive
	// its proportional share of first attempts.
	var seed [8]byte
	binary.LittleEndian.PutUint64(seed[:], deriveOpenAISelectionSeed(req))
	firstOffset := int(xxhash.Sum64(seed[:]) % uint64(len(accounts)))
	firstBatch := firstOffset / openAIGuardedLoadBatchSize
	batchCount := (len(accounts) + openAIGuardedLoadBatchSize - 1) / openAIGuardedLoadBatchSize
	for offset := 0; offset < min(batchCount, openAIGuardedMaxLoadBatches) && !budget.acquireExhausted(); offset++ {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		batchIndex := (firstBatch + offset) % batchCount
		start := batchIndex * openAIGuardedLoadBatchSize
		batch := accounts[start:min(start+openAIGuardedLoadBatchSize, len(accounts))]
		loads, err := s.service.concurrencyService.GetAccountsLoadBatch(ctx, buildOpenAIAccountLoadRequest(batch))
		if err != nil || len(loads) != len(batch) {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		plan := s.buildOpenAIAccountLoadPlan(ctx, req, batch, loads)
		result, _, err := s.tryAcquireOpenAISelectionOrderWithBudget(ctx, req, plan.selectionOrder, budget)
		if result != nil || err != nil {
			return result, plan.loadSkew, err
		}
	}
	return nil, 0, ctx.Err()
}
