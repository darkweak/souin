package middleware

import (
	"testing"
	"time"

	"github.com/darkweak/souin/pkg/storage"
	"github.com/darkweak/souin/pkg/storage/types"
	"github.com/darkweak/souin/tests"
	"github.com/darkweak/storages/core"
	"go.uber.org/zap"
)

type namedStorer struct {
	types.Storer
	id string
}

func (n *namedStorer) Uuid() string { return n.id }

func newNamedStorer(t *testing.T, id string) *namedStorer {
	t.Helper()
	storer, err := storage.Factory(tests.MockConfiguration(tests.BaseConfiguration))
	if err != nil {
		t.Fatal(err)
	}

	return &namedStorer{Storer: storer, id: id}
}

// expire stores an undecodable mapping, which any eviction walk deletes.
func expire(storer types.Storer) {
	_ = storer.Set(core.MappingKeyPrefix+"key", []byte("invalid"), time.Hour)
}

func evicted(storer types.Storer, within time.Duration) bool {
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if storer.Get(core.MappingKeyPrefix+"key") == nil {
			return true
		}
	}

	return false
}

func TestMappingEvictionFollowsTheLatestLiveStorer(t *testing.T) {
	const interval = 20 * time.Millisecond
	logger := zap.NewNop().Sugar()
	first, second := newNamedStorer(t, t.Name()), newNamedStorer(t, t.Name())

	releaseFirst := registerMappingKeysEviction(logger, []types.Storer{first}, interval)
	expire(first)
	if !evicted(first, 2*time.Second) {
		t.Fatal("the first storer should be walked")
	}

	// The next configuration provisions another instance of the same storage.
	releaseSecond := registerMappingKeysEviction(logger, []types.Storer{second}, interval)
	expire(second)
	if !evicted(second, 2*time.Second) {
		t.Fatal("the storer of the latest handler should be walked")
	}

	// That configuration is rejected: the running one is walked again.
	releaseSecond()
	releaseSecond()
	expire(first)
	if !evicted(first, 2*time.Second) {
		t.Fatal("the first storer should be walked once the second one is released")
	}

	releaseFirst()
	evictionRegistryMu.Lock()
	_, found := evictionRegistry[first.Name()+"-"+first.Uuid()]
	evictionRegistryMu.Unlock()
	if found {
		t.Fatal("the eviction should be unregistered with its last handler")
	}
	time.Sleep(2 * interval)
	expire(first)
	if evicted(first, 5*interval) {
		t.Fatal("a released storer should not be walked anymore")
	}
}

func TestMappingEvictionAppliesTheLatestInterval(t *testing.T) {
	logger := zap.NewNop().Sugar()
	storer := newNamedStorer(t, t.Name())

	defer registerMappingKeysEviction(logger, []types.Storer{storer}, time.Hour)()
	expire(storer)
	defer registerMappingKeysEviction(logger, []types.Storer{storer}, 20*time.Millisecond)()
	if !evicted(storer, 2*time.Second) {
		t.Fatal("a shorter interval should not wait for the end of the previous one")
	}
}
