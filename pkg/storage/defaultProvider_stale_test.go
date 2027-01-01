package storage

import (
	"testing"
	"time"

	"github.com/darkweak/souin/tests"
)

func TestDefault_WithStale(t *testing.T) {
	storer, _ := Factory(tests.MockConfiguration(tests.BaseConfiguration))
	original := storer.(*Default)
	shared := original.WithStale(time.Hour)

	_ = shared.Set("key", []byte("value"), time.Minute)
	if string(original.Get("key")) != "value" {
		t.Error("both instances should share the same content")
	}
	if shared.stale != time.Hour {
		t.Errorf("unexpected stale duration %s", shared.stale)
	}

	_ = original.Reset()
	if shared.Get("key") != nil {
		t.Error("the reset should clear the shared content")
	}
}
