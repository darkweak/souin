package api

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/darkweak/storages/core"
	"github.com/darkweak/storages/simplefs"
	"github.com/pierrec/lz4/v4"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/proto"

	"github.com/darkweak/souin/pkg/rfc"
	"github.com/darkweak/souin/pkg/storage/types"
)

// SimpleFS keeps the path of a file as the value of a response key, so a raw
// Set of the rewritten response would leave the file behind and make every
// read fail.
func TestSoftPurgeKeepsSimpleFSResponseOnDisk(t *testing.T) {
	for name, purge := range map[string]func(*SouinAPI){
		"exact":  func(s *SouinAPI) { s.SoftPurge("page") },
		"regexp": func(s *SouinAPI) { s.SoftPurgeMatching("^page-e.$") },
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			observed, logs := observer.New(zap.ErrorLevel)
			store, err := simplefs.Factory(
				core.CacheProvider{Path: dir, Configuration: map[string]interface{}{"path": dir, "size": 100, "directory_size": "10MB"}}, zap.New(observed).Sugar(), 0,
			)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Init(); err != nil {
				t.Fatal(err)
			}

			const key = "page-en"
			expiry := time.Now().Add(time.Hour).Format(time.RFC3339Nano)
			stored := []byte("HTTP/1.1 200 OK\r\nContent-Length: 4\r\nX-Souin-Stored-Expiry: " + expiry + "\r\n\r\nbody")
			if err = store.SetMultiLevel("page", key, stored, http.Header{"Accept-Language": {"en"}}, "v1", time.Hour, "original"); err != nil {
				t.Fatal(err)
			}
			path := store.MapKeys(key)[""]

			purge(&SouinAPI{storers: []types.Storer{store}})

			if got := store.MapKeys(key)[""]; got != path {
				t.Fatalf("the response key must keep pointing at its file, got %q want %q", got, path)
			}

			onDisk, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			res, err := http.ReadResponse(bufio.NewReader(lz4.NewReader(bytes.NewReader(onDisk))), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			if body, _ := io.ReadAll(res.Body); string(body) != "body" || !rfc.IsSoftPurged(res.Header) {
				t.Fatalf("the file must hold the soft purged response, got %q %v", body, res.Header)
			}

			var mapping core.StorageMapper
			if err = proto.Unmarshal([]byte(store.MapKeys(core.MappingKeyPrefix + "page")[""]), &mapping); err != nil {
				t.Fatal(err)
			}
			entry := mapping.GetMapping()[key]
			if entry.GetEtag() != "v1" || entry.GetRealKey() != "original" || len(entry.GetVariedHeaders()["Accept-Language"].GetHeaderValue()) != 1 {
				t.Fatalf("the variant metadata must survive, got %v", entry)
			}

			if logs.Len() != 0 {
				t.Fatalf("reading the response back must not fail: %v", logs.All())
			}
		})
	}
}
