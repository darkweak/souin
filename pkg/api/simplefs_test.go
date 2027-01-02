package api

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/darkweak/souin/pkg/rfc"
	"github.com/darkweak/souin/pkg/storage/types"
	"github.com/darkweak/storages/core"
	"github.com/darkweak/storages/simplefs"
	"github.com/pierrec/lz4/v4"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/proto"
)

func TestSoftPurgeSimpleFS(t *testing.T) {
	for _, mode := range []string{"exact", "regexp"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			logger, logs := observer.New(zap.ErrorLevel)
			store, err := simplefs.Factory(core.CacheProvider{Path: dir, Configuration: map[string]interface{}{"path": dir, "size": 100, "directory_size": "10MB"}}, zap.New(logger).Sugar(), 0)
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Init(); err != nil {
				t.Fatal(err)
			}
			api := SouinAPI{storers: []types.Storer{store}}
			const key = "page-en"
			value := []byte("HTTP/1.1 200 OK\r\nContent-Length: 4\r\nX-Souin-Stored-Expiry: " + time.Now().Add(time.Hour).Format(time.RFC3339Nano) + "\r\n\r\nbody")
			if err = store.SetMultiLevel("page", key, value, http.Header{"Accept-Language": {"en"}}, "v1", time.Hour, "original"); err != nil {
				t.Fatal(err)
			}
			path := store.MapKeys(key)[""]
			if mode == "exact" {
				api.SoftPurge("page")
			} else {
				api.SoftPurgeMatching("^page-e.$")
			}
			if store.MapKeys(key)[""] != path {
				t.Fatal("soft purge replaced the file path")
			}
			disk, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(disk, store.Get(key)) {
				t.Fatal("cached response differs from file")
			}
			res, err := http.ReadResponse(bufio.NewReader(lz4.NewReader(bytes.NewReader(disk))), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil || string(body) != "body" || !rfc.IsSoftPurged(res.Header) {
				t.Fatalf("invalid soft-purged response: %q %v %v", body, res.Header, err)
			}
			var mapping core.StorageMapper
			if err = proto.Unmarshal(storedMapping(store, "page"), &mapping); err != nil {
				t.Fatal(err)
			}
			entry := mapping.GetMapping()[key]
			if entry.GetEtag() != "v1" || entry.GetRealKey() != "original" || len(entry.GetVariedHeaders()["Accept-Language"].GetHeaderValue()) != 1 {
				t.Fatalf("lost variant metadata: %v", entry)
			}
			if logs.Len() != 0 {
				t.Fatal(logs.All())
			}
		})
	}
}
