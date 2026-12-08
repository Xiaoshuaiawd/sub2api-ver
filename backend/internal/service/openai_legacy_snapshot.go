package service

import (
	"errors"
	"os"
)

// openAILegacySnapshotEnabled enables the in-process group snapshot cache and
// the sticky-session membership fast path for the OpenAI legacy scheduler.
// Set POOL_LEGACY_SNAPSHOT=1 to activate.
var openAILegacySnapshotEnabled = os.Getenv("POOL_LEGACY_SNAPSHOT") == "1"

// ErrOpenAIAccountStateUnavailable is returned when the in-process snapshot
// cache encounters a Redis error reading scheduling state.
var ErrOpenAIAccountStateUnavailable = errors.New("openai account state unavailable")
