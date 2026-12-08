package service

import "context"

// LegacyOpenAIAccountSnapshot is an immutable view of decoded Redis scheduling
// metadata. The selected account must still pass current Redis and DB checks.
type LegacyOpenAIAccountSnapshot struct {
	accounts []*Account
	ids      map[int64]struct{}
}

// NewLegacyOpenAIAccountSnapshot takes ownership of a freshly decoded snapshot.
func NewLegacyOpenAIAccountSnapshot(accounts []*Account) LegacyOpenAIAccountSnapshot {
	ids := make(map[int64]struct{}, len(accounts))
	for _, account := range accounts {
		ids[account.ID] = struct{}{}
	}
	return LegacyOpenAIAccountSnapshot{accounts: accounts, ids: ids}
}

func (s LegacyOpenAIAccountSnapshot) Len() int { return len(s.accounts) }

func (s LegacyOpenAIAccountSnapshot) Contains(accountID int64) bool {
	_, ok := s.ids[accountID]
	return ok
}

// Account returns a value copy so eligibility can initialize request-local lazy
// caches. Treat nested metadata (maps, pointers and slices) as read-only.
func (s LegacyOpenAIAccountSnapshot) Account(i int) Account { return *s.accounts[i] }

// RequestAccounts returns a per-request slice of value copies. Treat each
// account's nested metadata (maps, pointers and slices) as read-only.
func (s LegacyOpenAIAccountSnapshot) RequestAccounts() []Account {
	result := make([]Account, len(s.accounts))
	for i, a := range s.accounts {
		result[i] = *a
	}
	return result
}

type legacyOpenAIAccountSnapshotReader interface {
	GetLegacyOpenAIAccountSnapshot(context.Context, SchedulerBucket) (LegacyOpenAIAccountSnapshot, bool, error)
}

// ListLegacyOpenAIAccountSnapshot is opt-in for the legacy OpenAI engine. A
// miss leaves the current list/DB fallback path to the caller.
func (s *SchedulerSnapshotService) ListLegacyOpenAIAccountSnapshot(ctx context.Context, groupID *int64) (LegacyOpenAIAccountSnapshot, bool, error) {
	if s == nil {
		return LegacyOpenAIAccountSnapshot{}, false, nil
	}
	reader, ok := s.cache.(legacyOpenAIAccountSnapshotReader)
	if !ok {
		return LegacyOpenAIAccountSnapshot{}, false, nil
	}
	bucket := s.bucketFor(groupID, PlatformOpenAI, SchedulerModeSingle)
	return reader.GetLegacyOpenAIAccountSnapshot(ctx, bucket)
}

type legacyOpenAIStickyMembershipReader interface {
	HasLegacyOpenAIStickyMember(context.Context, SchedulerBucket, int64) (bool, error)
}

func (s *SchedulerSnapshotService) HasLegacyOpenAIStickyMember(ctx context.Context, groupID *int64, accountID int64) (bool, error) {
	if s == nil {
		return false, nil
	}
	reader, ok := s.cache.(legacyOpenAIStickyMembershipReader)
	if !ok {
		return false, nil
	}
	return reader.HasLegacyOpenAIStickyMember(ctx, s.bucketFor(groupID, PlatformOpenAI, SchedulerModeSingle), accountID)
}
