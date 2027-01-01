package httpcache

import (
	"fmt"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddytest"
	"github.com/darkweak/storages/core"
)

var hitRegexp = regexp.MustCompile(`; hit; `)

const reloadCaddyfile = `
	{
		admin localhost:2999
		http_port 9080
		cache {
			ttl %s
			stale %s
			mapping_eviction_interval 500ms
		}
	}
	localhost:9080 {
		route /reload-* {
			cache
			header X-Config %d
			respond "Hello reload"
		}
	}`

// resetDefaultStorage drops the default storage kept across reloads, for the
// tests requesting a URL another test already stored.
func resetDefaultStorage(t *testing.T) {
	t.Helper()
	core.ResetRegisteredStorages()
}

// liveMappings returns the mappings held by the storer the running
// configuration serves from, expired ones included.
func liveMappings(t *testing.T) map[string]string {
	t.Helper()

	app, err := caddy.ActiveContext().App(moduleName)
	if err != nil {
		t.Fatalf("no running cache app: %v", err)
	}

	return app.(*SouinApp).Storers[0].MapKeys(core.MappingKeyPrefix)
}

func hasMapping(t *testing.T, path string) bool {
	t.Helper()
	_, found := liveMappings(t)["GET-http-localhost:9080-"+path]

	return found
}

func getCacheStatus(t *testing.T, path string) string {
	t.Helper()
	resp, err := http.Get("http://localhost:9080" + path)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	_ = resp.Body.Close()

	return resp.Header.Get("Cache-Status")
}

// Every reload starts the new configuration before it stops the previous one,
// the eviction must follow the storer that serves the requests (#909).
func TestReloadKeepsEvictingTheServingStorer(t *testing.T) {
	tester := caddytest.NewTester(t)
	for i := 0; i < 4; i++ {
		tester.InitServer(fmt.Sprintf(reloadCaddyfile, "1s", "1s", i), "caddyfile")

		path := fmt.Sprintf("/reload-evict-%d", i)
		getCacheStatus(t, path)
		if !hasMapping(t, path) {
			t.Fatalf("configuration %d: %s should be stored, got %v", i, path, liveMappings(t))
		}

		deadline := time.Now().Add(6 * time.Second)
		for hasMapping(t, path) {
			if time.Now().After(deadline) {
				t.Fatalf("configuration %d: the expired mapping of %s has never been evicted", i, path)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func TestReloadKeepsTheDefaultStorageContent(t *testing.T) {
	tester := caddytest.NewTester(t)
	tester.InitServer(fmt.Sprintf(reloadCaddyfile, "60s", "60s", 0), "caddyfile")
	getCacheStatus(t, "/reload-keep")

	for i := 1; i < 4; i++ {
		tester.InitServer(fmt.Sprintf(reloadCaddyfile, "60s", "60s", i), "caddyfile")
		if status := getCacheStatus(t, "/reload-keep"); !hitRegexp.MatchString(status) {
			t.Fatalf("reload %d: the response should still be cached, got %q", i, status)
		}
	}
}
