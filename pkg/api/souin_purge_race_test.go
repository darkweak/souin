package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/darkweak/souin/pkg/storage"
	"github.com/darkweak/souin/pkg/storage/types"
	"github.com/darkweak/souin/pkg/surrogate/providers"
	"github.com/darkweak/souin/tests"
	"github.com/darkweak/storages/core"
)

// hookedStorer runs onDelete once, when the given key is deleted.
type hookedStorer struct {
	types.Storer
	key      string
	onDelete func()
}

func (h *hookedStorer) Delete(key string) {
	h.Storer.Delete(key)

	if key == h.key && h.onDelete != nil {
		hook := h.onDelete
		h.onDelete = nil
		hook()
	}
}

func TestHandleRequest_PurgeKeepsTheResponsesIndexedMeanwhile(t *testing.T) {
	const (
		tag   = "tag"
		first = "GET-http-domain.com-/first"
		late  = "GET-http-domain.com-/late"
	)

	cases := map[string]func(basePath string) *http.Request{
		"PURGE": func(basePath string) *http.Request {
			rq := httptest.NewRequest("PURGE", basePath, nil)
			rq.Header.Set("Surrogate-Key", tag)

			return rq
		},
		"group invalidation": func(basePath string) *http.Request {
			return httptest.NewRequest(http.MethodPost, basePath, strings.NewReader(`{"type":"group","groups":["`+tag+`"],"purge":true}`))
		},
		"group invalidation keeping the mapping": func(basePath string) *http.Request {
			return httptest.NewRequest(http.MethodPost, basePath, strings.NewReader(`{"type":"group","groups":["`+tag+`"],"purge":false}`))
		},
	}

	for name, newRequest := range cases {
		t.Run(name, func(t *testing.T) {
			config := tests.MockConfiguration(tests.BaseConfiguration)

			memoryStorer, err := storage.Factory(config)
			if err != nil {
				t.Fatalf("Impossible to create the storer, %v given", err)
			}

			storer := &hookedStorer{Storer: memoryStorer, key: first}
			core.RegisterStorage(storer)
			s := initializeSouin(config, []types.Storer{storer}, providers.SurrogateFactory(config, storer.Name()+"-"+storer.Uuid()))

			storeTaggedResponse(t, s, storer, first, tag)

			// Another response with the same tag is stored while the purge is
			// deleting the first one.
			storer.onDelete = func() { storeTaggedResponse(t, s, storer, late, tag) }

			s.HandleRequest(httptest.NewRecorder(), newRequest(s.GetBasePath()))

			if storer.onDelete != nil {
				t.Fatal("The purge should delete the first response")
			}
			if len(storer.Get(first)) != 0 {
				t.Error("The first response should be purged")
			}
			if !isIndexedUnder(s, tag, late) {
				t.Errorf("The response stored during the purge should stay indexed, %+v given", s.surrogateStorage.List())
			}

			s.HandleRequest(httptest.NewRecorder(), newRequest(s.GetBasePath()))

			if len(storer.Get(late)) != 0 {
				t.Error("The next purge should reach the response stored during the previous one")
			}
		})
	}
}

func TestHandleRequest_PurgeSeveralSurrogateKeys(t *testing.T) {
	s, storer := mockPurgeAPI(t)

	keys := map[string]string{
		"GET-http-domain.com-/one":   "one",
		"GET-http-domain.com-/two":   "two",
		"GET-http-domain.com-/both":  "one, two",
		"GET-http-domain.com-/other": "other",
	}
	for key, tags := range keys {
		storeTaggedResponse(t, s, storer, key, tags)
	}

	purgeSurrogateKey(s, "one, two")

	for key, tags := range keys {
		if kept := len(storer.Get(key)) != 0; kept != (tags == "other") {
			t.Errorf("The response %s tagged %q: kept is %v", key, tags, kept)
		}
	}

	tags := s.surrogateStorage.List()
	if tags["one"] != "" || tags["two"] != "" {
		t.Errorf("The purged tags should be removed, %+v given", tags)
	}
	if !isIndexedUnder(s, "other", "GET-http-domain.com-/other") {
		t.Errorf("The other tag should be kept, %+v given", tags)
	}
}

// dedicatedStorer is registered under its own name, apart from the cache storer.
type dedicatedStorer struct{ types.Storer }

func (dedicatedStorer) Uuid() string { return "dedicated-purge" }

func TestHandleRequest_PurgeRemovesTheTagFromADedicatedStorer(t *testing.T) {
	config := tests.MockConfiguration(tests.BaseConfiguration)

	cache, err := storage.Factory(config)
	if err != nil {
		t.Fatalf("Impossible to create the cache storer, %v given", err)
	}

	tagStorer, err := storage.Factory(config)
	if err != nil {
		t.Fatalf("Impossible to create the surrogate storer, %v given", err)
	}

	dedicated := dedicatedStorer{tagStorer}
	core.RegisterStorage(dedicated)
	s := initializeSouin(config, []types.Storer{cache}, providers.SurrogateFactory(config, dedicated.Name()+"-"+dedicated.Uuid()))

	const key = "GET-http-domain.com-/dedicated"
	storeTaggedResponse(t, s, cache, key, "tag")

	if !isIndexedUnder(s, "tag", key) || len(cache.MapKeys("SURROGATE_")) != 0 {
		t.Fatal("The tag should be stored on the dedicated storer only")
	}

	purgeSurrogateKey(s, "tag")

	if len(cache.Get(key)) != 0 {
		t.Error("The response should be purged")
	}
	if left := s.surrogateStorage.List()["tag"]; left != "" {
		t.Errorf("The tag should be removed from the dedicated storer, %s left", left)
	}
}
