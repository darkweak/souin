package providers

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type nopPurgeLogger struct{}

func (nopPurgeLogger) Errorf(string, ...interface{}) {}
func (nopPurgeLogger) Warnf(string, ...interface{})  {}

type purgeCall struct {
	tags       []string
	everything bool
}

// stubCloudflare records each purge request and answers with the next status
// in statuses (200 once they run out).
type stubCloudflare struct {
	mu       sync.Mutex
	calls    []purgeCall
	statuses []int
}

func (s *stubCloudflare) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Tags            []string `json:"tags"`
		PurgeEverything bool     `json:"purge_everything"`
	}
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &body)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, purgeCall{tags: body.Tags, everything: body.PurgeEverything})
	status := http.StatusOK
	if len(s.statuses) > 0 {
		status, s.statuses = s.statuses[0], s.statuses[1:]
	}
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "7")
	}
	w.WriteHeader(status)
}

// testPurger runs a purger on a fake clock: sleep advances it and is recorded.
func testPurger(t *testing.T, plan cloudflarePlan, stub *stubCloudflare) (*cloudflarePurger, *[]time.Duration) {
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	now := time.Unix(1_700_000_000, 0)
	sleeps := &[]time.Duration{}
	p := newCloudflarePurger(
		float64(plan.requests)/plan.window.Seconds(),
		float64(plan.burst),
		func(body []byte) (*http.Request, error) {
			return http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(string(body)))
		},
		nopPurgeLogger{},
		func() time.Time { return now },
		func(d time.Duration) {
			*sleeps = append(*sleeps, d)
			now = now.Add(d)
		},
	)

	return p, sleeps
}

func drain(p *cloudflarePurger) {
	for p.sendNext() {
	}
}

func tagList(n int) []string {
	tags := make([]string, n)
	for i := range tags {
		tags[i] = fmt.Sprintf("/_api/component/%d", i)
	}
	return tags
}

func TestCloudflarePurger_DeduplicatesAndSendsUpTo100TagsPerRequest(t *testing.T) {
	stub := &stubCloudflare{}
	p, _ := testPurger(t, cloudflarePlans["pro"], stub)

	p.purge(tagList(150))
	p.purge(append(tagList(100), "", "/_api/other", "/_api/other"))
	drain(p)

	if len(stub.calls) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(stub.calls))
	}
	if len(stub.calls[0].tags) != 100 || len(stub.calls[1].tags) != 51 {
		t.Errorf("expected 100 + 51 tags, got %d + %d", len(stub.calls[0].tags), len(stub.calls[1].tags))
	}
}

func TestCloudflarePurger_WaitsForATokenOnceTheBurstIsUsed(t *testing.T) {
	stub := &stubCloudflare{}
	p, sleeps := testPurger(t, cloudflarePlans["free"], stub)

	for i := 0; i < 26; i++ {
		p.purge([]string{fmt.Sprintf("/_api/page/%d", i)})
		drain(p)
	}

	if len(stub.calls) != 26 {
		t.Fatalf("expected 26 requests, got %d", len(stub.calls))
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 12*time.Second {
		t.Errorf("expected one 12s wait before the 26th request, got %v", *sleeps)
	}
}

func TestCloudflarePurger_CoalescesABacklogIntoOnePurgeEverything(t *testing.T) {
	stub := &stubCloudflare{}
	p, _ := testPurger(t, cloudflarePlans["free"], stub)

	// 31 requests' worth: more than the 25 burst plus a minute's 5.
	p.purge(tagList(3001))
	drain(p)

	if len(stub.calls) != 1 || !stub.calls[0].everything {
		t.Fatalf("expected one purge everything, got %+v", stub.calls)
	}

	// 30 requests' worth can be sent within the minute, so stays tag purges.
	stub.calls = nil
	p.tokens = 25
	p.purge(tagList(3000))
	drain(p)
	if len(stub.calls) != 30 || stub.calls[0].everything {
		t.Fatalf("expected 30 tag purges, got %d", len(stub.calls))
	}
}

func TestCloudflarePurger_FlushReplacesQueuedTags(t *testing.T) {
	stub := &stubCloudflare{}
	p, _ := testPurger(t, cloudflarePlans["pro"], stub)

	p.purge(tagList(10))
	p.purgeEverything()
	p.purge(tagList(5))
	drain(p)

	if len(stub.calls) != 1 || !stub.calls[0].everything {
		t.Fatalf("expected only a purge everything, got %+v", stub.calls)
	}
}

func TestCloudflarePurger_RetriesA429AfterRetryAfter(t *testing.T) {
	stub := &stubCloudflare{statuses: []int{http.StatusTooManyRequests}}
	p, sleeps := testPurger(t, cloudflarePlans["pro"], stub)

	p.purge([]string{"/_api/a"})
	drain(p)

	if len(stub.calls) != 2 || stub.calls[1].tags[0] != "/_api/a" {
		t.Fatalf("expected the purge to be sent again, got %+v", stub.calls)
	}
	if len(*sleeps) != 1 || (*sleeps)[0] != 7*time.Second {
		t.Errorf("expected a 7s wait from Retry-After, got %v", *sleeps)
	}
}

func TestCloudflarePurger_RetriesA429PurgeEverything(t *testing.T) {
	stub := &stubCloudflare{statuses: []int{http.StatusTooManyRequests, http.StatusBadGateway}}
	p, _ := testPurger(t, cloudflarePlans["pro"], stub)

	p.purgeEverything()
	drain(p)

	if len(stub.calls) != 3 || !stub.calls[2].everything {
		t.Fatalf("expected the purge everything to be sent three times, got %+v", stub.calls)
	}
}

func TestCloudflarePurger_DropsAPurgeCloudflareRefuses(t *testing.T) {
	stub := &stubCloudflare{statuses: []int{http.StatusForbidden}}
	p, _ := testPurger(t, cloudflarePlans["pro"], stub)

	p.purge([]string{"/_api/a"})
	drain(p)

	if len(stub.calls) != 1 {
		t.Fatalf("expected a refused purge not to be retried, got %d requests", len(stub.calls))
	}
}

func TestCloudflarePurgeLimits(t *testing.T) {
	cases := []struct {
		env   map[string]string
		rate  float64
		burst float64
	}{
		{map[string]string{}, 5.0 / 60, 25},
		{map[string]string{"CLOUDFLARE_PURGE_PLAN": "Pro"}, 5, 25},
		{map[string]string{"CLOUDFLARE_PURGE_PLAN": "enterprise"}, 50, 500},
		{map[string]string{"CLOUDFLARE_PURGE_PLAN": "nope"}, 5.0 / 60, 25},
		{map[string]string{"CLOUDFLARE_PURGE_PLAN": "business", "CLOUDFLARE_PURGE_REQUESTS": "2", "CLOUDFLARE_PURGE_BURST": "10"}, 2, 10},
		{map[string]string{"CLOUDFLARE_PURGE_REQUESTS": "3", "CLOUDFLARE_PURGE_WINDOW": "1m"}, 3.0 / 60, 25},
		{map[string]string{"CLOUDFLARE_PURGE_WINDOW": "soon", "CLOUDFLARE_PURGE_BURST": "-1"}, 5.0 / 60, 25},
	}
	for _, c := range cases {
		rate, burst := cloudflarePurgeLimits(func(k string) string { return c.env[k] }, nopPurgeLogger{})
		if rate != c.rate || burst != c.burst {
			t.Errorf("%v: expected %v/s burst %v, got %v/s burst %v", c.env, c.rate, c.burst, rate, burst)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	if d := retryAfter("30", now); d != 30*time.Second {
		t.Errorf("expected 30s, got %s", d)
	}
	if d := retryAfter(now.Add(time.Minute).UTC().Format(http.TimeFormat), now); d != time.Minute {
		t.Errorf("expected 1m, got %s", d)
	}
	if d := retryAfter("", now); d != 0 {
		t.Errorf("expected 0, got %s", d)
	}
}

func TestCloudflarePurger_RunSendsQueuedPurgesInTheBackground(t *testing.T) {
	stub := &stubCloudflare{}
	srv := httptest.NewServer(stub)
	t.Cleanup(srv.Close)
	p := newCloudflarePurger(5, 25, func(body []byte) (*http.Request, error) {
		return http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(string(body)))
	}, nopPurgeLogger{}, time.Now, time.Sleep)
	go p.run()

	p.purge([]string{"/_api/a"})
	p.purgeEverything()
	deadline := time.Now().Add(5 * time.Second)
	for {
		stub.mu.Lock()
		n := len(stub.calls)
		stub.mu.Unlock()
		if n >= 1 {
			p.mu.Lock()
			idle := !p.everything && len(p.pending) == 0
			p.mu.Unlock()
			if idle {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the queued purges were never sent")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
