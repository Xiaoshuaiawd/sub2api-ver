package service

import (
	"context"
	"time"
)

// IntelligenceLLMSharedCache is the cross-instance cache used by the
// intelligence LLM classifier. The Redis implementation lives in repository;
// the service package only depends on this small interface.
type IntelligenceLLMSharedCache interface {
	GetIntelligenceLLMResult(ctx context.Context, key string) (*IntelligenceLLMResult, bool, error)
	SetIntelligenceLLMResult(ctx context.Context, key string, result IntelligenceLLMResult, ttl time.Duration) error
	AcquireIntelligenceLLMLock(ctx context.Context, key string, ttl time.Duration) (string, bool, error)
	ReleaseIntelligenceLLMLock(ctx context.Context, key, token string) error
}
