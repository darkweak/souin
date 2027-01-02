package providers

import (
	"bytes"
	"math/bits"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/darkweak/souin/configurationtypes"
	"github.com/darkweak/souin/pkg/rfc"
	"github.com/darkweak/souin/pkg/storage/types"
	"github.com/darkweak/storages/core"
)

const (
	cdnCacheControl       = "CDN-Cache-Control"
	cacheGroupKey         = "Cache-Groups"
	surrogateKey          = "Surrogate-Key"
	surrogateControl      = "Surrogate-Control"
	cacheControl          = "Cache-Control"
	noStoreDirective      = "no-store"
	souinStorageSeparator = ","
	souinCacheControl     = "Souin-Cache-Control"
	fastlyCacheControl    = "Fastly-Cache-Control"
	edgeCacheTag          = "Edge-Cache-Tag"
	cacheTags             = "Cache-Tags"
	cacheTag              = "Cache-Tag"

	surrogatePrefix = "SURROGATE_"
)

var storageToInfiniteTTLMap = map[string]time.Duration{
	"BADGER":                 types.OneYearDuration,
	"ETCD":                   types.OneYearDuration,
	"GO-REDIS":               types.OneYearDuration,
	"NUTS":                   0,
	"OLRIC":                  types.OneYearDuration,
	"OTTER":                  types.OneYearDuration,
	"REDIS":                  -1,
	"SIMPLEFS":               0,
	types.DefaultStorageName: types.OneYearDuration,
}

func (s *baseStorage) ParseHeaders(value string) []string {
	res := strings.Split(value, s.parent.getHeaderSeparator())
	for i, v := range res {
		res[i] = strings.TrimSpace(v)
	}

	return res
}

// structuredFieldHeaders are the cache control headers defined as RFC 8941
// Structured Fields. One that fails to parse conveys nothing and must be
// skipped entirely, letting the next candidate decide instead.
var structuredFieldHeaders = map[string]bool{
	cdnCacheControl:  true,
	surrogateControl: true,
}

func getCandidateHeader(header http.Header, getCandidates func() []string) (string, string) {
	candidates := getCandidates()
	for _, candidate := range candidates {
		h := header.Get(candidate)
		if h == "" {
			continue
		}

		if structuredFieldHeaders[candidate] && !rfc.IsValidCacheControlDictionary(h) {
			continue
		}

		return candidate, h
	}

	return candidates[len(candidates)-1], ""
}

func isSafeHTTPMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}

	return false
}

func uniqueTag(values []string) []string {
	tmp := make(map[string]bool)
	list := []string{}

	for _, item := range values {
		if item == "" {
			continue
		}
		if _, found := tmp[item]; !found {
			tmp[item] = true

			if strings.Contains(item, "%") {
				item, _ = url.QueryUnescape(item)
			}
			list = append(list, item)
		}
	}

	return list
}

type keysRegexpInner struct {
	Headers map[string]*regexp.Regexp
	Url     *regexp.Regexp
}

type baseStorage struct {
	parent     SurrogateInterface
	Storage    types.Storer
	Keys       map[string]configurationtypes.SurrogateKeys
	keysRegexp map[string]keysRegexpInner
	dynamic    bool
	keepStale  bool
	logger     core.Logger
	duration   time.Duration
	// pruneDead is set when the tags live in the cache storer itself, so a
	// member whose cache entry is gone can be found and dropped.
	pruneDead bool

	mu       sync.Mutex
	writeMu  sync.Mutex
	pending  map[string]*pendingKeys
	draining bool
}

func (s *baseStorage) init(config configurationtypes.AbstractConfigurationInterface, defaultStorerName string) {
	if configuration, ok := config.GetSurrogateKeys()["_configuration"]; ok {
		storer := core.GetRegisteredStorer(configuration.Storer)
		if storer == nil {
			storer = core.GetRegisteredStorer(types.DefaultStorageName + "-")
			if storer == nil {
				config.GetLogger().Errorf("Impossible to retrieve the storers %s for the surrogate-keys from it's configuration", configuration.Storer)
			}
		}

		s.Storage = storer
	} else {
		s.pruneDead = true
		config.GetLogger().Debugf("Try to load the storer %s as surrogate backend", defaultStorerName)
		storer := core.GetRegisteredStorer(defaultStorerName)
		if storer == nil {
			config.GetLogger().Errorf("Impossible to retrieve the storers %s for the surrogate-keys fallback to the default storage", configuration.Storer)
			storer = core.GetRegisteredStorer(types.DefaultStorageName + "-")
			if storer == nil {
				config.GetLogger().Error("Impossible to retrieve the default storer")
			}
		}

		s.Storage = storer
	}

	s.Keys = config.GetSurrogateKeys()
	s.keepStale = config.GetDefaultCache().GetCDN().Strategy != "hard"
	keysRegexp := make(map[string]keysRegexpInner, len(s.Keys))
	baseRegexp := regexp.MustCompile(".+")

	for key, regexps := range s.Keys {
		headers := make(map[string]*regexp.Regexp, len(regexps.Headers))
		for hk, hv := range regexps.Headers {
			headers[hk] = baseRegexp
			if hv != "" {
				headers[hk] = regexp.MustCompile(hv)
			}
		}

		innerKey := keysRegexpInner{Headers: headers, Url: baseRegexp}

		if regexps.URL != "" {
			innerKey.Url = regexp.MustCompile(regexps.URL)
		}

		keysRegexp[key] = innerKey
	}

	s.dynamic = config.GetDefaultCache().GetCDN().Dynamic
	s.logger = config.GetLogger()
	s.keysRegexp = keysRegexp
	s.duration = storageToInfiniteTTLMap[s.Storage.Name()]
}

// pruneThreshold is the member count from which a tag stored as a joined
// string gets its dead members dropped. Below it a tag is cheap to rewrite.
const pruneThreshold = 1024

type pendingKeys struct {
	seen  map[string]struct{}
	order []string
}

// storeTag queues the cache key under the tag. A single drainer writes the
// queued keys in batches: storing must never wait on, or pile goroutines
// behind, the rewrite of a large tag.
func (s *baseStorage) storeTag(tag string, cacheKey string) {
	s.mu.Lock()
	if s.pending == nil {
		s.pending = make(map[string]*pendingKeys)
	}

	keys, ok := s.pending[tag]
	if !ok {
		keys = &pendingKeys{seen: make(map[string]struct{})}
		s.pending[tag] = keys
	}

	if _, found := keys.seen[cacheKey]; !found {
		keys.seen[cacheKey] = struct{}{}
		keys.order = append(keys.order, cacheKey)
	}

	startDrain := !s.draining
	s.draining = true
	s.mu.Unlock()

	if startDrain {
		go s.drain()
	}
}

func (s *baseStorage) drain() {
	for {
		if !s.flushPending() {
			s.mu.Lock()
			if len(s.pending) == 0 {
				s.draining = false
				s.mu.Unlock()

				return
			}
			s.mu.Unlock()
		}
	}
}

// flushPending writes every queued key and reports whether there was any.
func (s *baseStorage) flushPending() bool {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	batch := s.pending
	s.pending = nil
	s.mu.Unlock()

	if len(batch) == 0 {
		return false
	}

	setStorer, isSetStorer := s.Storage.(core.SetStorer)
	for tag, keys := range batch {
		s.logger.Debugf("Store the tag %s", tag)

		// Native sets avoid rereading and rewriting the whole tag value.
		if isSetStorer {
			_ = setStorer.AddToSet(surrogatePrefix+tag, keys.order, s.duration)

			continue
		}

		s.appendToTag(tag, keys)
	}

	return true
}

// isCached reports whether the cache entry a tag member points to still exists.
func (s *baseStorage) isCached(member []byte) bool {
	key := string(member)
	if bytes.IndexByte(member, '%') >= 0 {
		if unescaped, err := url.QueryUnescape(key); err == nil {
			key = unescaped
		}
	}

	return s.Storage.Get(key) != nil
}

func (s *baseStorage) appendToTag(tag string, keys *pendingKeys) {
	current := s.Storage.Get(surrogatePrefix + tag)

	var members [][]byte
	for rest := current; len(rest) > 0; {
		member := rest
		if i := bytes.IndexByte(rest, souinStorageSeparator[0]); i >= 0 {
			member, rest = rest[:i], rest[i+1:]
		} else {
			rest = nil
		}

		if len(member) == 0 {
			continue
		}

		members = append(members, member)
		delete(keys.seen, string(member))
	}

	if len(keys.seen) == 0 {
		return
	}

	// The cache drops its entries on its own, while a tag never forgets a
	// member: without pruning, requests that each create a cache entry grow
	// the tag forever. Its dead members are dropped every time the tag
	// doubles in size, which keeps the cost proportional to the rewrite.
	previous, next := len(members), len(members)+len(keys.seen)
	if s.pruneDead && next >= pruneThreshold && bits.Len(uint(previous)) < bits.Len(uint(next)) {
		live := members[:0]
		for _, member := range members {
			if s.isCached(member) {
				live = append(live, member)
			}
		}

		s.logger.Debugf("Pruned %d dead keys from the tag %s", len(members)-len(live), tag)
		members = live
	}

	size := 0
	for _, member := range members {
		size += len(member) + len(souinStorageSeparator)
	}
	for _, key := range keys.order {
		size += len(key) + len(souinStorageSeparator)
	}

	value := make([]byte, 0, size)
	for _, member := range members {
		if len(value) > 0 {
			value = append(value, souinStorageSeparator...)
		}
		value = append(value, member...)
	}
	for _, key := range keys.order {
		if _, missing := keys.seen[key]; !missing {
			continue
		}

		if len(value) > 0 {
			value = append(value, souinStorageSeparator...)
		}
		value = append(value, key...)
	}

	_ = s.Storage.Set(surrogatePrefix+tag, value, s.duration)
}

func (*baseStorage) candidateStore(tag string) bool {
	return !strings.Contains(tag, noStoreDirective)
}

func (*baseStorage) getOrderedSurrogateKeyHeadersCandidate() []string {
	return []string{
		cacheGroupKey,
		surrogateKey,
		edgeCacheTag,
		cacheTags,
	}
}

func (*baseStorage) getOrderedSurrogateControlHeadersCandidate() []string {
	return []string{
		souinCacheControl,
		surrogateControl,
		cdnCacheControl,
		cacheControl,
	}
}

func (s *baseStorage) GetSurrogateControl(header http.Header) (string, string) {
	return getCandidateHeader(header, s.parent.getOrderedSurrogateControlHeadersCandidate)
}

func (s *baseStorage) GetSurrogateControlName() string {
	return s.parent.getOrderedSurrogateControlHeadersCandidate()[0]
}

func (s *baseStorage) getSurrogateKey(header http.Header) string {
	_, v := getCandidateHeader(header, s.parent.getOrderedSurrogateKeyHeadersCandidate)
	return v
}

// readTag returns the cache keys indexed under the tag.
func (s *baseStorage) readTag(tag string) []string {
	if setStorer, ok := s.Storage.(core.SetStorer); ok {
		return setStorer.GetSet(surrogatePrefix + tag)
	}

	return strings.Split(string(s.Storage.Get(surrogatePrefix+tag)), souinStorageSeparator)
}

func (s *baseStorage) purgeTag(tag string) []string {
	toInvalidate := s.readTag(tag)

	s.logger.Debugf("Purge the tag %s", tag)

	if !s.keepStale {
		s.Storage.Delete(surrogatePrefix + tag)
	}

	return toInvalidate
}

// takeTag returns the cache keys indexed under the tag and removes the tag
// before the caller deletes them. A response stored from then on is indexed
// under a new tag value. Removing the tag after the deletions would drop that
// response from the index, and no later purge could reach it.
func (s *baseStorage) takeTag(tag string) []string {
	s.logger.Debugf("Purge the tag %s", tag)

	// The batch writer holds the same lock, so nothing is indexed between the read and
	// the deletion by this instance.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	cacheKeys := s.readTag(tag)
	s.Storage.Delete(surrogatePrefix + tag)

	return cacheKeys
}

// Store will take the lead to store the cache key for each provided Surrogate-key
func (s *baseStorage) Store(response *http.Response, cacheKey, uri string) error {
	h := response.Header

	cacheKey = url.QueryEscape(cacheKey)

	_, v := s.parent.GetSurrogateControl(h)
	if controls := s.ParseHeaders(v); len(controls) > 1 || (len(controls) == 1 && controls[0] != "") {
		if !slices.ContainsFunc(controls, s.parent.candidateStore) {
			return nil
		}
	}

	// A response without any surrogate key parses as the single empty key.
	// Indexing it would gather every untagged response under one tag that
	// only grows, so only the URI tag is kept for those.
	for _, key := range s.ParseHeaders(s.parent.getSurrogateKey(h)) {
		if key != "" {
			s.storeTag(key, cacheKey)
		}
	}
	s.storeTag(uri, cacheKey)

	return nil
}

// Purge take the request headers as parameter, retrieve the associated cache keys for the Surrogate-Key given.
// It returns an array which one contains the cache keys to invalidate.
func (s *baseStorage) Purge(header http.Header) (cacheKeys []string, surrogateKeys []string) {
	surrogates := s.ParseHeaders(s.parent.getSurrogateKey(header))
	s.flushPending()
	toInvalidate := []string{}
	for _, su := range surrogates {
		toInvalidate = append(toInvalidate, s.takeTag(su)...)
	}

	s.logger.Debugf("Purge the following tags: %+v", toInvalidate)

	return uniqueTag(toInvalidate), surrogates
}

// Invalidate the grouped responses from the Cache-Group-Invalidation HTTP response header
func (s *baseStorage) Invalidate(method string, headers http.Header) {
	if groups := headers["Cache-Group-Invalidation"]; !isSafeHTTPMethod(method) && len(groups) > 0 {
		s.flushPending()
		for _, group := range groups {
			s.purgeTag(group)
		}
	}
}

// List returns the stored keys associated to resources
func (s *baseStorage) List() map[string]string {
	s.flushPending()

	// Set-backed tags are invisible to MapKeys, which only reads string values.
	if setStorer, ok := s.Storage.(core.SetStorer); ok {
		keys := map[string]string{}

		_ = setStorer.WalkSets(surrogatePrefix, func(key string, members []string) bool {
			keys[key] = strings.Join(members, souinStorageSeparator)

			return true
		})

		return keys
	}

	return s.Storage.MapKeys(surrogatePrefix)
}

// Clear deletes every surrogate key entry and leaves the storer open, so the
// cache keeps storing afterwards.
func (s *baseStorage) Clear() {
	// Wait for the batch being written, then drop the queued keys: both would
	// otherwise restore tags stored before the flush.
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	s.pending = nil
	s.mu.Unlock()

	s.Storage.DeleteMany("^" + surrogatePrefix)
}

// Destruct method will shutdown properly the provider
func (s *baseStorage) Destruct() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	s.mu.Lock()
	s.pending = nil
	s.mu.Unlock()

	return s.Storage.Reset()
}
