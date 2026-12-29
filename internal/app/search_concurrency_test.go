package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrentSearchSingleKey(t *testing.T) {
	a := testApp(t)
	a.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	const body = `{"query":"cold burst","providers":["tavily"]}`
	var calls atomic.Int32
	release := make(chan struct{})
	setupTavily(t, a, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		select {
		case <-release:
			fmt.Fprint(w, validResult)
		case <-r.Context().Done():
		}
	})
	open := sync.OnceFunc(func() { close(release) })
	if _, err := a.addKey("tavily", "single", "fixture-key", 1, 1); err != nil {
		t.Fatal(err)
	}
	n := cap(a.searchSlots)
	responses := make(chan *httptest.ResponseRecorder, n)
	var wg sync.WaitGroup
	defer func() { open(); wg.Wait() }()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			responses <- call(a, "POST", "/v1/search", a.clientToken, body)
		}()
	}
	// One blocked upstream keeps all requests live until admission is full.
	deadline := time.After(5 * time.Second)
	for len(a.searchSlots) != n || calls.Load() == 0 {
		select {
		case w := <-responses:
			t.Fatalf("request finished before release, HTTP %d", w.Code)
		case <-deadline:
			t.Fatal("concurrent callers did not fill the available slots")
		case <-time.After(time.Millisecond):
		}
	}
	w := call(a, "POST", "/v1/search", a.clientToken, body)
	if w.Code != 429 || w.Header().Get("Retry-After") != "2" {
		t.Fatalf("overflow HTTP %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	open()
	wg.Wait()
	ids := make(map[string]bool)
	for i := 0; i < n; i++ {
		w := <-responses
		id := w.Header().Get("X-Request-ID")
		var out SearchOutput
		if w.Code != 200 || id == "" || ids[id] || json.Unmarshal(w.Body.Bytes(), &out) != nil ||
			len(out.Results) != 1 || out.Results[0].URL != "https://go.dev/doc/" || out.Routing.Source != "explicit" {
			t.Fatalf("request %d: HTTP %d, id=%q, body=%s", i, w.Code, id, w.Body)
		}
		ids[id] = true
	}
	w = call(a, "POST", "/v1/search", a.clientToken, body)
	var cached SearchOutput
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &cached) != nil || !cached.CacheHit ||
		calls.Load() != 1 || len(a.pending) != 0 || len(a.searchSlots) != 0 || len(a.flight) != 0 {
		t.Fatalf("expected one retrieval, a warm cache and no pending work, upstream calls=%d", calls.Load())
	}
	var logs, successes int
	if err := a.db.QueryRow("SELECT COUNT(*), SUM(ok) FROM requests").Scan(&logs, &successes); err != nil {
		t.Fatal(err)
	}
	if logs != n+2 || successes != n+1 || a.metrics.Rejected.Load() != 1 {
		t.Fatalf("logs=%d successes=%d rejected=%d", logs, successes, a.metrics.Rejected.Load())
	}
}

// Notify the test when a follower is actually selecting on its cancellation
// channel. No sleep or assumption about goroutine scheduling is needed.
type searchWaitContext struct {
	context.Context
	waiting func()
}

func (ctx searchWaitContext) Done() <-chan struct{} {
	ctx.waiting()
	return ctx.Context.Done()
}

func TestConcurrentSearchDisconnectDoesNotParkKey(t *testing.T) {
	a := testApp(t)
	entered, waiting := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	setupTavily(t, a, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			io.Copy(io.Discard, r.Body)
			close(entered)
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, validResult)
	})
	if _, err := a.addKey("tavily", "single", "fixture-key", 1, 1); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	leader, disconnect := context.WithCancel(ctx)
	defer disconnect()
	first := make(chan int, 1)
	go func() {
		r := httptest.NewRequest("POST", "/v1/search", strings.NewReader(`{"query":"cancel"}`)).WithContext(leader)
		r.Header.Set("Authorization", "Bearer "+a.clientToken)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		first <- w.Code
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("leader did not reach upstream")
	}
	result := make(chan SearchOutput, 1)
	go func() {
		follower := searchWaitContext{ctx, sync.OnceFunc(func() { close(waiting) })}
		out, err := a.search(follower, SearchInput{Query: "cancel"})
		if err != nil {
			t.Errorf("follower: %v", err)
		}
		result <- out
	}()
	select {
	case <-waiting:
	case <-ctx.Done():
		t.Fatal("follower did not join")
	}
	disconnect()
	status, out := <-first, <-result
	if status != 504 || len(out.Results) != 1 || calls.Load() != 2 || a.metrics.UpstreamFailures.Load() != 0 {
		t.Fatalf("leader=%d, follower attempts=%+v, calls=%d, upstream failures=%d",
			status, out.Attempts, calls.Load(), a.metrics.UpstreamFailures.Load())
	}
}

func TestConcurrentSearchCompletion(t *testing.T) {
	for _, mode := range []string{"success", "cancel waiter", "cancel leader", "empty result", "storage failure"} {
		t.Run(mode, func(t *testing.T) {
			a := &App{cache: make(map[string]cacheEntry)}
			key := searchKey{identity: "shared"}
			ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
			defer stop()
			leader, cancelLeader := context.WithCancel(ctx)
			defer cancelLeader()
			waiter, cancelWaiter := context.WithCancel(ctx)
			defer cancelWaiter()
			started, waiting, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			load := func() (SearchOutput, error) {
				if calls.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-leader.Done():
					}
					if mode == "empty result" {
						return SearchOutput{}, nil
					}
					if mode == "storage failure" {
						return SearchOutput{}, errStorage
					}
				}
				return SearchOutput{Results: []Hit{{Title: "ok"}}}, nil
			}
			run := func(c context.Context) <-chan error {
				done := make(chan error, 1)
				go func() {
					out, err := a.cachedSearch(c, key, false, load)
					if err == nil && mode != "empty result" && len(out.Results) != 1 {
						err = errors.New("missing result")
					}
					done <- err
				}()
				return done
			}
			first := run(leader)
			<-started
			second := run(searchWaitContext{waiter, sync.OnceFunc(func() { close(waiting) })})
			select {
			case <-waiting:
			case <-ctx.Done():
				t.Fatal("second caller never joined")
			}
			wantCalls := int32(1)
			var wantErr error
			switch mode {
			case "cancel waiter":
				cancelWaiter()
				if err := <-second; !errors.Is(err, context.Canceled) {
					t.Fatalf("waiter did not detach: %v", err)
				}
			case "cancel leader":
				cancelLeader()
				wantCalls = 2
				wantErr = context.Canceled
			case "storage failure":
				wantErr = errStorage
			}
			close(release)
			if err := <-first; !errors.Is(err, wantErr) {
				t.Fatalf("leader error %v, want %v", err, wantErr)
			}
			if mode != "cancel waiter" {
				if mode == "cancel leader" {
					wantErr = nil
				}
				if err := <-second; !errors.Is(err, wantErr) {
					t.Fatalf("follower error %v, want %v", err, wantErr)
				}
			}
			if calls.Load() != wantCalls || len(a.pending) != 0 {
				t.Fatalf("calls=%d pending=%d", calls.Load(), len(a.pending))
			}
			if mode == "storage failure" || mode == "empty result" {
				if out, err := a.cachedSearch(ctx, key, false, load); err != nil || out.CacheHit || len(out.Results) != 1 {
					t.Fatal("an unsuccessful search prevented retry")
				}
			}
		})
	}
}
