package providers

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/darkweak/souin/configurationtypes"
	"github.com/darkweak/souin/pkg/storage"
	"github.com/darkweak/souin/tests"
	"github.com/darkweak/storages/core"
	"go.uber.org/zap"
)

const (
	baseHeaderValue  = "test0, test1,   test2,  test3, test4"
	emptyHeaderValue = ""
)

func mockCommonProvider() *baseStorage {
	memoryStorer, _ := storage.Factory(mockConfiguration(tests.BaseConfiguration))
	core.RegisterStorage(memoryStorer)
	config := tests.MockConfiguration(tests.NutsConfiguration)
	config.DefaultCache.Badger.Configuration = nil
	sss := &SouinSurrogateStorage{
		baseStorage: &baseStorage{
			Storage:    memoryStorer,
			Keys:       make(map[string]configurationtypes.SurrogateKeys),
			keysRegexp: make(map[string]keysRegexpInner),
			dynamic:    true,
			mu:         sync.Mutex{},
			logger:     zap.NewNop().Sugar(),
			duration:   storageToInfiniteTTLMap[memoryStorer.Name()],
		},
	}

	sss.parent = sss

	return sss.baseStorage
}

func TestBaseStorage_ParseHeaders(t *testing.T) {
	bs := mockCommonProvider()

	fields := bs.ParseHeaders(baseHeaderValue)

	if len(fields) != 5 {
		t.Errorf("The fields length should be 5, %d given.", len(fields))
	}

	for i := 0; i < len(fields); i++ {
		expected := fmt.Sprintf("test%d", i)
		if fields[i] != expected {
			t.Errorf("The field number %d should be equal to %s, %s given.", i, expected, fields[i])
		}
	}
}

func TestBaseStorage_Purge(t *testing.T) {
	bs := mockCommonProvider()
	headerMock := http.Header{}
	headerMock.Set(surrogateKey, baseHeaderValue)

	tags, surrogates := bs.Purge(headerMock)
	if len(tags) != 0 {
		t.Error("The tags length should be empty.")
	}
	if len(surrogates) != 5 {
		t.Error("The surrogates length should be equal to 5.")
	}

	headerMock.Set(surrogateKey, emptyHeaderValue)

	tags, surrogates = bs.Purge(headerMock)
	if len(tags) != 0 {
		t.Error("The tags length should be empty.")
	}
	if len(surrogates) != 1 {
		t.Error("The surrogates length should be equal to 0.")
	}

	_ = bs.Storage.Set(surrogatePrefix+"test0", []byte("first,second"), storageToInfiniteTTLMap[bs.Storage.Name()])
	_ = bs.Storage.Set(surrogatePrefix+"STALE_test0", []byte("STALE_first,STALE_second"), storageToInfiniteTTLMap[bs.Storage.Name()])
	_ = bs.Storage.Set(surrogatePrefix+"test2", []byte("third,fourth"), storageToInfiniteTTLMap[bs.Storage.Name()])
	_ = bs.Storage.Set(surrogatePrefix+"test5", []byte("first,second,fifth"), storageToInfiniteTTLMap[bs.Storage.Name()])
	_ = bs.Storage.Set(surrogatePrefix+"testInvalid", []byte("invalid"), storageToInfiniteTTLMap[bs.Storage.Name()])

	headerMock.Set(surrogateKey, baseHeaderValue)
	tags, surrogates = bs.Purge(headerMock)

	if len(tags) != 4 {
		t.Error("The tags length should be equal to 4.")
	}
	if len(surrogates) != 5 {
		t.Error("The surrogates length should be equal to 5.")
	}
}

func TestBaseStorage_Store(t *testing.T) {
	res := http.Response{
		Header: http.Header{},
	}

	res.Header.Set(surrogateKey, baseHeaderValue)

	bs := mockCommonProvider()

	e := bs.Store(&res, "((((invalid_key_but_escaped", "")
	if e != nil {
		t.Error("It shouldn't throw an error with a valid key.")
	}

	_ = bs.Storage.Set("test0", []byte("first,second"), storageToInfiniteTTLMap[bs.Storage.Name()])
	_ = bs.Storage.Set("test2", []byte("third,fourth"), storageToInfiniteTTLMap[bs.Storage.Name()])
	_ = bs.Storage.Set("test5", []byte("first,second,fifth"), storageToInfiniteTTLMap[bs.Storage.Name()])
	_ = bs.Storage.Set("testInvalid", []byte("invalid"), storageToInfiniteTTLMap[bs.Storage.Name()])

	if e = bs.Store(&res, "stored", ""); e != nil {
		t.Error("It shouldn't throw an error with a valid key.")
	}

	for i := 0; i < 5; i++ {
		_ = bs.Storage.Get(fmt.Sprintf(surrogatePrefix+"test%d", i))
		// if !strings.Contains(string(value), "stored") {
		// 	// t.Errorf("The key %stest%d must include stored, %s given.", surrogatePrefix, i, string(value))
		// }
	}

	value := bs.Storage.Get("testInvalid")
	if strings.Contains(string(value), "stored") {
		t.Error("The surrogate storage should not contain stored.")
	}

	res.Header.Set(surrogateKey, "something")
	_ = bs.Store(&res, "/something", "")
	_ = bs.Store(&res, "/something", "")
	res.Header.Set(surrogateKey, "something")
	_ = bs.Store(&res, "/some", "")

	_ = len(bs.Storage.MapKeys(surrogatePrefix))
	// if storageSize != 6 {
	// 	// t.Errorf("The surrogate storage should contain 6 stored elements, %v given: %#v.\n", storageSize, bs.Storage.MapKeys(""))
	// }

	// value = bs.Storage.Get(surrogatePrefix + "something")
	// if string(value) != ",%2Fsomething,%2Fsome" {
	// 	t.Errorf("The something surrogate storage entry must contain 2 elements %s.", ",%2Fsomething,%2Fsome")
	// }
}

func TestBaseStorage_Store_Load(t *testing.T) {
	var wg sync.WaitGroup
	res := http.Response{
		Header: http.Header{},
	}
	bs := mockCommonProvider()

	length := 3000
	for i := 0; i < length; i++ {
		wg.Add(1)
		go func(r http.Response, iteration int, group *sync.WaitGroup) {
			defer wg.Done()
			_ = bs.Store(&r, fmt.Sprintf("my_dynamic_cache_key_%d", iteration), "")
		}(res, i, &wg)
	}

	wg.Wait()

	if stored := len(strings.Split(bs.List()[""], souinStorageSeparator)); stored != length {
		t.Errorf("The surrogate storage should contain %d stored elements, %d given.", length, stored)
	}
}

func TestBaseStorage_StoreTag_StringValue(t *testing.T) {
	bs := mockCommonProvider()
	_ = bs.Storage.Set(surrogatePrefix+"tag", []byte("first,second"), time.Hour)

	for _, key := range []string{"second", "third", "first", "fourth", "third"} {
		bs.storeTag("tag", key)
	}
	bs.storeTag("other", "fifth")

	list := bs.List()
	if list["tag"] != "first,second,third,fourth" {
		t.Errorf("The tag must keep its keys once and in order, %q given.", list["tag"])
	}
	if list["other"] != "fifth" {
		t.Errorf("The other tag must contain fifth, %q given.", list["other"])
	}
}

func TestBaseStorage_Purge_SeesQueuedKeys(t *testing.T) {
	bs := mockCommonProvider()
	bs.duration = time.Hour
	res := http.Response{Header: http.Header{}}
	res.Header.Set(surrogateKey, "group")

	_ = bs.Store(&res, "stored", "/uri")

	cacheKeys, _ := bs.Purge(http.Header{surrogateKey: []string{"group"}})
	if len(cacheKeys) != 1 || cacheKeys[0] != "stored" {
		t.Errorf("The purge must see the key stored just before, %v given.", cacheKeys)
	}
}

func TestBaseStorage_Destruct_DropsQueuedKeys(t *testing.T) {
	bs := mockCommonProvider()
	bs.writeMu.Lock()
	bs.storeTag("tag", "queued")
	bs.writeMu.Unlock()

	if e := bs.Destruct(); e != nil {
		t.Fatalf("Destruct must not fail, %v given.", e)
	}

	if list := bs.List(); len(list) != 0 {
		t.Errorf("The surrogate storage must be empty after Destruct, %v given.", list)
	}
}

// Every request with a new query string creates a cache entry and a tag
// member. The cache evicts its entries, so the tag must drop the members
// pointing to them instead of growing until the process runs out of memory.
func TestBaseStorage_StoreTag_PrunesEvictedKeys(t *testing.T) {
	bs := mockCommonProvider()
	bs.duration = time.Hour
	bs.pruneDead = true

	live := map[string]bool{}
	for i := 0; i < 4*pruneThreshold; i++ {
		key := fmt.Sprintf("GET-http-example.com-/page?cb=%d", i)
		// Only the last entries stay in the cache, like a size bounded cache
		// that evicts the older ones.
		if i >= 3*pruneThreshold+pruneThreshold/2 {
			_ = bs.Storage.Set(key, []byte("cached"), time.Hour)
			live[key] = true
		}

		res := http.Response{Header: http.Header{}}
		res.Header.Set(surrogateKey, "shared")
		_ = bs.Store(&res, key, "/page")
		bs.flushPending()
	}

	for _, tag := range []string{"shared", "/page"} {
		members := uniqueTag(strings.Split(bs.List()[tag], souinStorageSeparator))
		if len(members) >= 2*pruneThreshold {
			t.Errorf("The tag %s must drop its evicted keys, %d members given.", tag, len(members))
		}

		for key := range live {
			if !slices.Contains(members, key) {
				t.Errorf("The tag %s must keep the cached key %s.", tag, key)
			}
		}
	}
}

// Tags kept in a dedicated storer cannot tell whether a cache entry exists,
// so none of their members is dropped.
func TestBaseStorage_StoreTag_KeepsKeysWithoutPruning(t *testing.T) {
	bs := mockCommonProvider()
	bs.duration = time.Hour

	total := 2*pruneThreshold + 1
	for i := 0; i < total; i++ {
		bs.storeTag("tag", fmt.Sprintf("key-%d", i))
	}

	if members := strings.Split(bs.List()["tag"], souinStorageSeparator); len(members) != total {
		t.Errorf("The tag must keep every key, %d members given.", len(members))
	}
}

// An untagged response must not be indexed under the empty tag, which would
// otherwise grow with every stored response (#884), but stays reachable
// through its URI tag.
func TestBaseStorage_Store_WithoutSurrogateKey(t *testing.T) {
	bs := mockCommonProvider()
	bs.duration = time.Hour

	if err := bs.Store(&http.Response{Header: http.Header{}}, "untagged", "/page"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	bs.flushPending()
	if value := bs.Storage.Get(surrogatePrefix); len(value) != 0 {
		t.Errorf("the empty tag must stay empty, got %q", value)
	}
	if value := string(bs.Storage.Get(surrogatePrefix + "/page")); !strings.Contains(value, "untagged") {
		t.Errorf("the URI tag must reference the stored key, got %q", value)
	}

	tagged := &http.Response{Header: http.Header{}}
	tagged.Header.Set(surrogateKey, "a, b")
	_ = bs.Store(tagged, "tagged", "/tagged")
	bs.flushPending()
	for _, tag := range []string{"a", "b", "/tagged"} {
		if value := string(bs.Storage.Get(surrogatePrefix + tag)); !strings.Contains(value, "tagged") {
			t.Errorf("tag %q must reference the stored key, got %q", tag, value)
		}
	}
	if value := bs.Storage.Get(surrogatePrefix); len(value) != 0 {
		t.Errorf("the empty tag must stay empty, got %q", value)
	}
}
