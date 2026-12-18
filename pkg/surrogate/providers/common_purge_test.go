package providers

import (
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/darkweak/souin/pkg/storage/types"
)

// nativeSetStorer keeps the tags in native sets, as the redis storages do.
type nativeSetStorer struct {
	types.Storer
	sets  map[string][]string
	onGet func()
}

func (s *nativeSetStorer) AddToSet(key string, members []string, _ time.Duration) error {
	for _, member := range members {
		if !slices.Contains(s.sets[key], member) {
			s.sets[key] = append(s.sets[key], member)
		}
	}

	return nil
}

func (s *nativeSetStorer) GetSet(key string) []string {
	members := slices.Clone(s.sets[key])
	if s.onGet != nil {
		s.onGet()
	}

	return members
}

func (s *nativeSetStorer) WalkSets(string, func(string, []string) bool) error { return nil }

func (s *nativeSetStorer) Delete(key string) { delete(s.sets, key) }

func purgeHeader(tag string) http.Header {
	return http.Header{"Surrogate-Key": []string{tag}}
}

func TestBaseStorage_Purge_TakesTheTag(t *testing.T) {
	for _, keepStale := range []bool{true, false} {
		bases := map[string]*baseStorage{"string": mockCommonProvider(), "set": mockCommonProvider()}
		bases["set"].Storage = &nativeSetStorer{sets: map[string][]string{}}

		for name, bs := range bases {
			bs.keepStale = keepStale
			bs.duration = time.Minute
			bs.storeTag("taken", "first")
			bs.storeTag("taken", "second")

			keys, tags := bs.Purge(purgeHeader("taken"))
			slices.Sort(keys)

			if !reflect.DeepEqual(keys, []string{"first", "second"}) || !reflect.DeepEqual(tags, []string{"taken"}) {
				t.Errorf("%s, keepStale %v: unexpected purge result %v %v", name, keepStale, keys, tags)
			}

			if left, _ := bs.Purge(purgeHeader("taken")); slices.Contains(left, "first") || slices.Contains(left, "second") {
				t.Errorf("%s, keepStale %v: Purge should remove the tag, %v left", name, keepStale, left)
			}
		}
	}
}

// A tag stored between the read and the deletion must wait for the deletion.
func TestBaseStorage_Purge_BlocksStoreTag(t *testing.T) {
	bs := mockCommonProvider()
	storer := &nativeSetStorer{sets: map[string][]string{}}
	bs.Storage = storer
	bs.storeTag("locked", "first")

	stored := make(chan struct{})
	storer.onGet = func() {
		storer.onGet = nil

		go func() {
			bs.storeTag("locked", "late")
			close(stored)
		}()

		select {
		case <-stored:
		case <-time.After(100 * time.Millisecond):
		}
	}

	if keys, _ := bs.Purge(purgeHeader("locked")); !reflect.DeepEqual(keys, []string{"first"}) {
		t.Errorf("Purge should return the first key only, %v given", keys)
	}

	<-stored

	if keys, _ := bs.Purge(purgeHeader("locked")); !reflect.DeepEqual(keys, []string{"late"}) {
		t.Errorf("The key stored during the purge should stay indexed, %v given", keys)
	}
}
