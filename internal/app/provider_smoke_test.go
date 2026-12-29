package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const smokeQuery = "Go programming language documentation"

func smokeApp(t *testing.T) *App {
	t.Helper()
	t.Setenv("SAS_ADMIN_TOKEN", "")
	t.Setenv("SAS_CLIENT_TOKEN", "")
	a := testApp(t)
	a.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	return a
}

// Allow only the two exact, keyless requests produced by the real adapters.
// A change to a default endpoint or a fallback must fail before any I/O.
func allowedSmokeRequest(id string, r *http.Request) bool {
	q := url.QueryEscape(smokeQuery)
	var target string
	switch id {
	case "bing":
		target = "https://www.bing.com/search?count=10&format=rss&q=" + q
	case "duckduckgo":
		target = "https://html.duckduckgo.com/html/?q=" + q
	default:
		return false
	}
	return r.Method == http.MethodGet && r.URL.String() == target && r.Host == r.URL.Host &&
		(r.Body == nil || r.Body == http.NoBody) && len(r.Header) == 2 &&
		slices.Equal(r.Header.Values("Accept"), []string{defaultAccept}) &&
		slices.Equal(r.Header.Values("User-Agent"), []string{"UniAgentSearch/" + Version})
}

// Never put response text, error strings, result URLs or credentials in a report.
func probeProvider(a *App, id string, next http.RoundTripper) (string, int) {
	var calls atomic.Int32
	var sent bool
	var status int
	original := a.client.upstream.Transport
	defer func() { a.client.upstream.Transport = original }()
	a.client.upstream.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) != 1 || !allowedSmokeRequest(id, r) {
			return nil, errors.New("unexpected provider smoke request")
		}
		sent = true
		res, err := next.RoundTrip(r)
		if res != nil {
			status = res.StatusCode
		}
		return res, err
	})
	body, _ := json.Marshal(SearchInput{Query: smokeQuery, Providers: []string{id}, MaxResults: 3, NoCache: true})
	w := call(a, http.MethodPost, "/v1/search", a.clientToken, string(body))
	switch {
	case calls.Load() != 1 || !sent:
		return "unexpected request", 0
	case status == 0:
		return "network error or timeout", 0
	case status < 200 || status >= 300:
		return fmt.Sprintf("upstream HTTP %d", status), 0
	}
	var out SearchOutput
	if json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Query != smokeQuery || out.CacheHit ||
		out.Routing.Source != "explicit" || !slices.Equal(out.Routing.Providers, []string{id}) ||
		len(out.Attempts) != 1 || out.Attempts[0].Provider != id || out.Attempts[0].KeyID != 0 {
		return "invalid search response", 0
	}
	if !out.Attempts[0].OK || len(out.Results) == 0 {
		return "empty or unparseable results", 0
	}
	if w.Code != http.StatusOK || len(out.Results) > 3 || len(out.Results) > out.Attempts[0].Count {
		return "unexpected search status or count", 0
	}
	for _, hit := range out.Results {
		if canonical(hit.URL) == "" || strings.TrimSpace(hit.Title) == "" ||
			!slices.Equal(hit.Providers, []string{id}) || len(hit.Ranks) != 1 ||
			hit.Ranks[id] < 1 || hit.Ranks[id] > out.Attempts[0].Count {
			return "invalid result or provenance", 0
		}
	}
	return "pass", len(out.Results)
}

func providerSmokeReport(a *App, providers string, next http.RoundTripper) (string, bool) {
	var ids []string
	switch providers {
	case "both":
		ids = []string{"bing", "duckduckgo"}
	case "bing", "duckduckgo":
		ids = []string{providers}
	default:
		return "Expected bing, duckduckgo or both. No requests sent.\n", false
	}
	var report strings.Builder
	report.WriteString("| Provider | Outcome | Results | Time (ms) |\n| --- | --- | ---: | ---: |\n")
	ok := true
	for _, id := range ids {
		start := time.Now()
		outcome, count := probeProvider(a, id, next)
		fmt.Fprintf(&report, "| %s | %s | %d | %d |\n", id, outcome, count, time.Since(start).Milliseconds())
		ok = ok && outcome == "pass"
	}
	return report.String(), ok
}

func smokeFixture(r *http.Request) (*http.Response, error) {
	body := "<rss><channel><item><title>Fixture title</title><link>https://example.org/go</link></item></channel></rss>"
	if r.URL.Host == "html.duckduckgo.com" {
		body = `<div class="result"><a class="result__a" href="https://example.org/docs">Fixture title</a></div>`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func TestProviderSmokeSelection(t *testing.T) {
	a := smokeApp(t)
	for _, tc := range []struct {
		selection string
		calls     int
	}{
		{"bing", 1}, {"duckduckgo", 1}, {"both", 2},
		{"", 0}, {"all", 0}, {"tavily", 0}, {"bing,duckduckgo", 0},
	} {
		var calls int
		report, ok := providerSmokeReport(a, tc.selection, roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return smokeFixture(r)
		}))
		if calls != tc.calls || ok != (tc.calls > 0) || strings.Count(report, "| pass | 1 |") != tc.calls {
			t.Errorf("selection %q, calls %d, success %t, report %s", tc.selection, calls, ok, report)
		}
		if strings.Contains(report, "Fixture title") || strings.Contains(report, "example.org") {
			t.Error("report includes upstream content")
		}
	}
}

func TestProviderSmokeFailure(t *testing.T) {
	a := smokeApp(t)
	for _, tc := range []struct {
		code       int
		body, want string
	}{
		{0, "", "network error or timeout"},
		{302, "", "upstream HTTP 302"},
		{429, "private", "upstream HTTP 429"},
		{503, "private", "upstream HTTP 503"},
		{200, "<html>private</html>", "empty or unparseable results"},
		{200, "<rss>", "empty or unparseable results"},
		{200, "<rss><channel><item><link>https://private.example</link></item></channel></rss>", "invalid result or provenance"},
	} {
		var calls int
		report, ok := providerSmokeReport(a, "both", roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.Host != "www.bing.com" {
				return smokeFixture(r)
			}
			if tc.code == 0 {
				return nil, errors.New("private network details")
			}
			return &http.Response{
				StatusCode: tc.code,
				Header:     http.Header{"Location": {"https://private.example"}},
				Body:       io.NopCloser(strings.NewReader(tc.body)),
			}, nil
		}))
		if ok || calls != 2 || strings.Contains(report, "private") ||
			!strings.Contains(report, "| bing | "+tc.want+" | 0 |") || !strings.Contains(report, "| duckduckgo | pass | 1 |") {
			t.Errorf("wanted %q and a separate pass, got %d calls, success %t, report %s", tc.want, calls, ok, report)
		}
	}
}

func TestProviderSmokeDDGChallenge(t *testing.T) {
	a := smokeApp(t)
	report, ok := providerSmokeReport(a, "both", roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "www.bing.com" {
			return smokeFixture(r)
		}
		return &http.Response{
			StatusCode: http.StatusAccepted,
			Body:       io.NopCloser(strings.NewReader("<html>challenge</html>")),
		}, nil
	}))
	if ok || !strings.Contains(report, "| bing | pass | 1 |") ||
		!strings.Contains(report, "| duckduckgo | empty or unparseable results | 0 |") {
		t.Fatalf("a challenge must fail even if Bing succeeded: %s", report)
	}
}

func TestProviderSmokeRejectsUnexpectedRequests(t *testing.T) {
	a := smokeApp(t)
	var calls int
	next := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		for _, change := range []func(*http.Request){
			func(r *http.Request) { r.Header.Set("Authorization", "Bearer private") },
			func(r *http.Request) { r.Header.Set("Cookie", "private") },
			func(r *http.Request) { r.URL.RawQuery += "&extra=private" },
			func(r *http.Request) { r.Host = "other.example" },
			func(r *http.Request) { r.Method = http.MethodPost },
		} {
			altered := r.Clone(r.Context())
			change(altered)
			if allowedSmokeRequest("bing", altered) {
				t.Error("unexpected request allowed")
			}
		}
		return smokeFixture(r)
	})
	if _, ok := providerSmokeReport(a, "bing", next); !ok || calls != 1 {
		t.Fatal("expected one successful request")
	}
	if _, err := a.db.Exec("UPDATE providers SET base_url='https://other.example/search' WHERE id='bing'"); err != nil {
		t.Fatal(err)
	}
	if _, ok := providerSmokeReport(a, "bing", next); ok || calls != 1 {
		t.Error("changed origin reached the underlying transport or returned success")
	}
}
