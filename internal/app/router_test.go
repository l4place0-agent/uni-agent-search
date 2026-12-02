package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// drexAnswer is a success body: one route choice plus one depth score.
func drexAnswer(route string, confidence float64, probs map[string]float64, depth float64) string {
	if probs == nil {
		probs = map[string]float64{route: confidence}
	}
	b, _ := json.Marshal(map[string]any{
		"model": "drex-max-v1.1",
		"answers": map[string]any{
			"route": map[string]any{"type": "choice", "choice": route, "confidence": confidence, "probabilities": probs},
			"depth": map[string]any{"type": "score", "score": depth, "confidence": 0.9, "legend": []string{"one", "few", "broad"}},
		},
		"usage":              map[string]any{"input_tokens": 120, "output_tokens": 40},
		"evaluation_time_ms": 31.5,
		"request_id":         "req_test",
	})
	return string(b)
}

// enableRouter points the decision provider at a mock and gives it a key. The
// key value never leaves the test; nothing here reaches the real service.
func enableRouter(t *testing.T, a *App, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	up := httptest.NewServer(h)
	t.Cleanup(up.Close)
	if _, err := a.db.Exec(`UPDATE providers SET enabled=1,base_url=?,model='drex-latest',timeout_seconds=5 WHERE id='router'`, up.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("router", "drex", "nace_sk_test_decision_key", 1, 2); err != nil {
		t.Fatal(err)
	}
	return up
}

// onlyProviders disables every provider, then enables exactly the given ones, so
// a route decision is observable in the hit counts.
func onlyProviders(t *testing.T, a *App, ids ...string) {
	t.Helper()
	if _, err := a.db.Exec(`UPDATE providers SET enabled=0`); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if _, err := a.db.Exec(`UPDATE providers SET enabled=1 WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
	}
}

// rssMock is a Bing-shaped RSS response so keyless bing runs offline.
func rssMock(title, link string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><item><title>%s</title><link>%s</link><description>d</description></item></channel></rss>`, title, link)
	}
}

func tavilyMock(hits int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		items := []string{}
		for i := 0; i < hits; i++ {
			items = append(items, fmt.Sprintf(`{"title":"t%d","url":"https://example.com/%d","content":"c%d"}`, i, i, i))
		}
		fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(items, ","))
	}
}

// TestRouteCandidatesOnlyOfferUsableProviders is the invariant that keeps a
// decision honest: a route may never name a provider that is disabled or has no
// usable key, because that request would fail for a reason the model could not
// know about.
func TestRouteCandidatesOnlyOfferUsableProviders(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily", "zhihu")
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	// zhihu is enabled but keyless-less: it must not appear in a candidate set.
	providers, err := a.providers()
	if err != nil {
		t.Fatal(err)
	}
	usable, err := a.usableProviders(providers)
	if err != nil {
		t.Fatal(err)
	}
	searchable := []Provider{}
	for _, p := range providers {
		if p.Kind != "decision" {
			searchable = append(searchable, p)
		}
	}
	candidates := routeCandidates(searchable, usable)
	if len(candidates) == 0 {
		t.Fatal("expected candidates")
	}
	for _, c := range candidates {
		for _, id := range c.Providers {
			if !usable[id] {
				t.Fatalf("route %s offers unusable provider %s", c.Label, id)
			}
			if id == "zhihu" {
				t.Fatalf("route %s offers zhihu, which has no key", c.Label)
			}
		}
	}
	again := routeCandidates(searchable, usable)
	if fmt.Sprint(candidates) != fmt.Sprint(again) {
		t.Fatalf("candidate set is not deterministic: %v vs %v", candidates, again)
	}
}

// TestApplyDecisionRejectsUntrustedOutput: the model's answer is input, not
// configuration. Unknown labels, wrong types and missing fields must be refused
// rather than mapped onto a provider set.
func TestApplyDecisionRejectsUntrustedOutput(t *testing.T) {
	candidates := []routeCandidate{
		{Label: "web_general", Providers: []string{"bing"}, MaxResults: 8},
		{Label: "api_search", Providers: []string{"tavily"}, MaxResults: 8},
	}
	conf := func(v float64) *float64 { return &v }
	label := func(v string) *string { return &v }
	for _, tc := range []struct {
		name   string
		answer map[string]decisionAnswer
		wantOK bool
	}{
		{"valid", map[string]decisionAnswer{"route": {Type: "choice", Choice: label("api_search"), Confidence: conf(0.91)}}, true},
		{"missing answer", map[string]decisionAnswer{}, false},
		{"wrong type", map[string]decisionAnswer{"route": {Type: "noul", Choice: label("api_search")}}, false},
		{"nil choice", map[string]decisionAnswer{"route": {Type: "choice"}}, false},
		{"label outside candidates", map[string]decisionAnswer{"route": {Type: "choice", Choice: label("made_up_route"), Confidence: conf(0.99)}}, false},
		{"provider id used as label", map[string]decisionAnswer{"route": {Type: "choice", Choice: label("tavily"), Confidence: conf(0.99)}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routing, err := applyDecision(decisionResponse{Answers: tc.answer, Model: "drex-max-v1.1"}, candidates, "drex-latest")
			if tc.wantOK != (err == nil) {
				t.Fatalf("got err=%v want ok=%v", err, tc.wantOK)
			}
			if err != nil {
				if routing.Providers != nil {
					t.Fatalf("rejected decision must not produce providers: %+v", routing)
				}
				return
			}
			if fmt.Sprint(routing.Providers) != "[tavily]" {
				t.Fatalf("chosen route must map to its own providers, got %v", routing.Providers)
			}
		})
	}
}

// TestApplyDecisionDepthAdjustsMaxResults checks the score question is used. The
// candidate's own default is 12 so both directions are observable: a shallow
// request must come down to 8, a deep one stays at 12.
func TestApplyDecisionDepthAdjustsMaxResults(t *testing.T) {
	candidates := []routeCandidate{{Label: "api_search", Providers: []string{"tavily"}, MaxResults: 12}}
	for _, tc := range []struct {
		depth float64
		want  int
	}{{0.2, 8}, {0.9, 12}, {1.7, 12}} {
		score := tc.depth
		choice := "api_search"
		confidence := 0.9
		resp := decisionResponse{Answers: map[string]decisionAnswer{
			"route": {Type: "choice", Choice: &choice, Confidence: &confidence},
			"depth": {Type: "score", Score: &score},
		}}
		routing, err := applyDecision(resp, candidates, "drex-latest")
		if err != nil {
			t.Fatal(err)
		}
		if routing.MaxResults != tc.want {
			t.Fatalf("depth %v: max_results %d want %d", tc.depth, routing.MaxResults, tc.want)
		}
		if routing.DepthScore == nil || *routing.DepthScore != tc.depth {
			t.Fatalf("depth score must be reported, got %v", routing.DepthScore)
		}
	}
}

// TestDecisionPayloadDoesNotRewriteQuery: routing selects a path, it does not
// change the retrieval terms, so the query must reach the model verbatim.
func TestDecisionPayloadDoesNotRewriteQuery(t *testing.T) {
	const q = "Go conncurrent  concelation"
	in := SearchInput{Query: q, IncludeDomains: []string{"go.dev"}}
	candidates := []routeCandidate{
		{Label: "web_general", Description: "d", Providers: []string{"bing"}},
		{Label: "api_search", Description: "d2", Providers: []string{"tavily"}},
	}
	raw, err := decisionPayload("drex-latest", in, candidates)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Model     string         `json:"model"`
		State     map[string]any `json:"state"`
		Questions map[string]struct {
			Type     string          `json:"type"`
			Criteria json.RawMessage `json:"criteria"`
		} `json:"questions"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	if body.Model != "drex-latest" {
		t.Fatalf("model not sent: %q", body.Model)
	}
	if body.State["query"] != q {
		t.Fatalf("query was rewritten: %q", body.State["query"])
	}
	route, ok := body.Questions["route"]
	if !ok || route.Type != "choice" {
		t.Fatalf("route question must be a choice, got %+v", body.Questions)
	}
	var labels map[string]any
	if err := json.Unmarshal(route.Criteria, &labels); err != nil {
		t.Fatalf("choice criteria must be an object: %v", err)
	}
	if len(labels) != 2 {
		t.Fatalf("criteria must be exactly the candidate labels, got %v", labels)
	}
	for label := range labels {
		if label != "web_general" && label != "api_search" {
			t.Fatalf("unexpected label %q offered to the model", label)
		}
	}
	depth, ok := body.Questions["depth"]
	if !ok || depth.Type != "score" {
		t.Fatal("depth question missing or not a score")
	}
	var levels []string
	if err := json.Unmarshal(depth.Criteria, &levels); err != nil || len(levels) < 2 {
		t.Fatalf("score criteria must be an ordered label array, got %s (%v)", depth.Criteria, err)
	}
}

// TestDecisionErrorMapping pins the key-pool consequence of each status: a bad
// key is disabled, an unfunded account is a long cooldown on a valid key, and
// our own malformed request must not burn the credential.
func TestDecisionErrorMapping(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		status       int
		wantRetry    bool
		wantCooldown bool
	}{
		{401, true, false},
		{402, true, true},
		{422, false, false},
		{429, true, true},
		{503, false, true},
		{529, false, true},
		{500, false, true},
	} {
		outcome := classifyProviderOutcome(decisionError(tc.status, http.Header{}), now)
		if outcome.status != tc.status {
			t.Fatalf("status %d: outcome status %d", tc.status, outcome.status)
		}
		if outcome.retry != tc.wantRetry {
			t.Fatalf("status %d: retry %v want %v", tc.status, outcome.retry, tc.wantRetry)
		}
		if (outcome.cooldown > 0) != tc.wantCooldown {
			t.Fatalf("status %d: cooldown %d want cooldown=%v", tc.status, outcome.cooldown, tc.wantCooldown)
		}
	}
	// A 402 must park longer than a minute: retrying an unfunded account on the
	// normal 429 schedule is exactly the loop the docs warn about.
	if outcome := classifyProviderOutcome(decisionError(402, http.Header{}), now); outcome.cooldown-now.Unix() < 3600 {
		t.Fatalf("402 cooldown too short: %d", outcome.cooldown)
	}
}

func TestDetectLanguage(t *testing.T) {
	for _, tc := range []struct{ q, want string }{
		{"Go HTTP server", "other"},
		{"如何用 Go 写一个 HTTP 服务", "cjk"},
		{"how to 写 Go", "other"},
		{"", "other"},
	} {
		if got := detectLanguage(tc.q); got != tc.want {
			t.Fatalf("detectLanguage(%q)=%q want %q", tc.q, got, tc.want)
		}
	}
}

func TestValidateRouteInput(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   SearchInput
		ok   bool
	}{
		{"plain", SearchInput{Query: "q"}, true},
		{"auto", SearchInput{Query: "q", Route: "auto"}, true},
		{"all", SearchInput{Query: "q", Route: "all"}, true},
		{"unknown route", SearchInput{Query: "q", Route: "fast"}, false},
		{"route and providers", SearchInput{Query: "q", Route: "auto", Providers: []string{"bing"}}, false},
		{"empty query", SearchInput{Query: "   "}, false},
		{"too long", SearchInput{Query: strings.Repeat("字", 2001)}, false},
		{"max results over", SearchInput{Query: "q", MaxResults: 21}, false},
		{"max results unset is valid", SearchInput{Query: "q", MaxResults: 0}, true},
	} {
		in := tc.in
		err := validateRouteInput(&in)
		if tc.ok != (err == nil) {
			t.Fatalf("%s: err=%v ok=%v", tc.name, err, tc.ok)
		}
	}
}

// --- API level: the decision must actually change which upstreams are called ---

// TestAutoRouteCallsOnlyTheChosenProvider is the end-to-end claim of this
// feature: one question, one decision, and only the chosen path is contacted.
func TestAutoRouteCallsOnlyTheChosenProvider(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	var bingHits, tavilyHits atomic.Int64
	bing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bingHits.Add(1)
		rssMock("Bing hit", "https://go.dev/doc/")(w, r)
	}))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tavilyHits.Add(1)
		tavilyMock(2)(w, r)
	}))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("api_search", 0.88, map[string]float64{"api_search": 0.88, "web_general": 0.09, "keyless_only": 0.03}, 0.9))
	})
	w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server graceful shutdown"}`)
	if w.Code != 200 {
		t.Fatalf("search failed: %d %s", w.Code, w.Body)
	}
	var out SearchOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("decision model calls = %d, want 1", calls.Load())
	}
	if out.Routing.Source != "decision_model" || out.Routing.Route != "api_search" {
		t.Fatalf("unexpected routing: %+v", out.Routing)
	}
	if fmt.Sprint(out.Routing.Providers) != "[tavily]" {
		t.Fatalf("routing providers = %v", out.Routing.Providers)
	}
	if tavilyHits.Load() == 0 {
		t.Fatal("chosen provider was not called")
	}
	if bingHits.Load() != 0 {
		t.Fatalf("unchosen provider was called %d times", bingHits.Load())
	}
	if len(out.Attempts) != 1 || out.Attempts[0].Provider != "tavily" {
		t.Fatalf("attempts must match the route: %+v", out.Attempts)
	}
}

// TestAutoRouteFallsBackWhenDecisionModelFails: routing is an optimization, so
// a broken model must never break search. The response keeps the failure
// visible instead of pretending the broad route was chosen on purpose.
func TestAutoRouteFallsBackWhenDecisionModelFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
	}{
		{"upstream 500", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "boom", http.StatusInternalServerError) }},
		{"malformed json", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "{not json") }},
		{"unknown label", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, drexAnswer("totally_made_up", 0.99, nil, 1))
		}},
		{"low confidence", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, drexAnswer("api_search", 0.21, map[string]float64{"api_search": 0.21, "web_general": 0.20, "keyless_only": 0.19}, 0.5))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testApp(t)
			onlyProviders(t, a, "bing", "tavily")
			var bingHits, tavilyHits atomic.Int64
			bing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				bingHits.Add(1)
				rssMock("Bing hit", "https://go.dev/doc/")(w, r)
			}))
			t.Cleanup(bing.Close)
			tav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tavilyHits.Add(1)
				tavilyMock(1)(w, r)
			}))
			t.Cleanup(tav.Close)
			if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
				t.Fatal(err)
			}
			if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
				t.Fatal(err)
			}
			if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
				t.Fatal(err)
			}
			enableRouter(t, a, tc.h)
			w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server"}`)
			if w.Code != 200 {
				t.Fatalf("search must still succeed: %d %s", w.Code, w.Body)
			}
			var out SearchOutput
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Routing.Source != "default" || !out.Routing.Degraded || out.Routing.Reason == "" {
				t.Fatalf("fallback must be reported as degraded: %+v", out.Routing)
			}
			if len(out.Routing.Providers) != 2 {
				t.Fatalf("fallback must use every usable provider, got %v", out.Routing.Providers)
			}
			if bingHits.Load() == 0 || tavilyHits.Load() == 0 {
				t.Fatalf("both providers must run on fallback: bing=%d tavily=%d", bingHits.Load(), tavilyHits.Load())
			}
			if len(out.Routing.Attempts) == 0 {
				t.Fatal("a degraded route must keep the decision attempts for diagnosis")
			}
			if len(out.Results) == 0 {
				t.Fatal("fallback must still return results")
			}
		})
	}
}

// TestDecisionIsCachedPerQuery: routing is billed per call, so repeating the
// same question must not repeat the decision.
func TestDecisionIsCachedPerQuery(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(tavilyMock(1))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("web_general", 0.9, nil, 0.9))
	})
	for i := 0; i < 3; i++ {
		w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server","no_cache":true}`)
		if w.Code != 200 {
			t.Fatalf("search %d failed: %d %s", i, w.Code, w.Body)
		}
		var out SearchOutput
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Routing.Route != "web_general" {
			t.Fatalf("search %d lost the cached route: %+v", i, out.Routing)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("decision model calls = %d, want 1 for three identical queries", calls.Load())
	}
}

// TestExplicitProvidersAndRouteAllSkipDecisionModel: an explicit choice is not
// a decision to be overruled.
func TestExplicitProvidersAndRouteAllSkipDecisionModel(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(tavilyMock(1))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("web_general", 0.9, nil, 0.9))
	})
	for _, body := range []string{`{"query":"Go","providers":["bing"]}`, `{"query":"Go","route":"all"}`} {
		w := call(a, http.MethodPost, "/v1/search", a.clientToken, body)
		if w.Code != 200 {
			t.Fatalf("%s failed: %d %s", body, w.Code, w.Body)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("decision model must not be consulted for an explicit choice: %d calls", calls.Load())
	}
}

// TestSingleDistinctRouteDoesNotAskTheModel: when every candidate resolves to
// the same provider set there is nothing to decide, so the model must not be
// called and the path must not be reported as degraded.
func TestSingleDistinctRouteDoesNotAskTheModel(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("web_general", 0.9, nil, 0.9))
	})
	w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server"}`)
	if w.Code != 200 {
		t.Fatalf("search failed: %d %s", w.Code, w.Body)
	}
	var out SearchOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatalf("a single distinct route must not be sent to the model: %d calls", calls.Load())
	}
	if out.Routing.Degraded || out.Routing.Source != "default" {
		t.Fatalf("nothing degraded happened, so it must not be reported: %+v", out.Routing)
	}
}

// TestCachedRouteIsNotRunWhenItsProviderStopsBeingUsable: a cached decision
// must never run a provider that entered cooldown since it was made. With one
// route left there is nothing to decide, so the model is not called either.
func TestCachedRouteIsNotRunWhenItsProviderStopsBeingUsable(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	var tavilyCalls atomic.Int64
	tav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tavilyCalls.Add(1)
		tavilyMock(1)(w, r)
	}))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var decisions atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		decisions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("api_search", 0.9, nil, 0.9))
	})
	if w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go","no_cache":true}`); w.Code != 200 {
		t.Fatalf("first search failed: %d %s", w.Code, w.Body)
	}
	if tavilyCalls.Load() != 1 {
		t.Fatalf("first search must use the chosen provider, got %d calls", tavilyCalls.Load())
	}
	// Cool the only tavily key down without touching the configuration epoch:
	// the cached decision survives, but its provider is no longer usable.
	if _, err := a.db.Exec(`UPDATE api_keys SET cooldown_until=? WHERE provider_id='tavily'`, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go","no_cache":true}`)
	if w.Code != 200 {
		t.Fatalf("second search must still answer: %d %s", w.Code, w.Body)
	}
	var out SearchOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if tavilyCalls.Load() != 1 {
		t.Fatalf("a cooled-down provider must not be called again, got %d calls", tavilyCalls.Load())
	}
	// The fallback is the pre-feature set: every ENABLED provider, including the
	// one whose key is cooling. It must still be attempted and reported rather
	// than silently dropped from the response.
	if fmt.Sprint(out.Routing.Providers) != "[bing tavily]" {
		t.Fatalf("fallback must keep every enabled provider, got %+v", out.Routing)
	}
	if out.Routing.Degraded {
		t.Fatalf("one usable route left is not a degradation: %+v", out.Routing)
	}
	reported := false
	for _, attempt := range out.Attempts {
		if attempt.Provider == "tavily" && attempt.Error != "" {
			reported = true
		}
	}
	if !reported {
		t.Fatalf("the unusable provider must appear in attempts, got %+v", out.Attempts)
	}
	if len(out.Results) == 0 {
		t.Fatal("the surviving provider must still return results")
	}
	if decisions.Load() != 1 {
		t.Fatalf("with one route left the model must not be asked again, got %d decisions", decisions.Load())
	}
}

// TestCachedRouteIsRedecidedWhenAnotherRouteRemains covers the other branch: the
// cached provider is unusable but the decision is still meaningful, so it is
// taken again instead of reusing a path that can no longer run.
func TestCachedRouteIsRedecidedWhenAnotherRouteRemains(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily", "exa")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(tavilyMock(1))
	t.Cleanup(tav.Close)
	exa := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"results":[{"title":"exa hit","url":"https://exa.example/1","text":"t"}]}`)
	}))
	t.Cleanup(exa.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='exa'`, exa.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("exa", "main", "exa-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var decisions atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		decisions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("api_search", 0.9, nil, 0.9))
	})
	if w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go","no_cache":true}`); w.Code != 200 {
		t.Fatalf("first search failed: %d %s", w.Code, w.Body)
	}
	if _, err := a.db.Exec(`UPDATE api_keys SET cooldown_until=? WHERE provider_id='tavily'`, time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go","no_cache":true}`)
	if w.Code != 200 {
		t.Fatalf("second search failed: %d %s", w.Code, w.Body)
	}
	var out SearchOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if decisions.Load() != 2 {
		t.Fatalf("a still-meaningful decision must be retaken, got %d", decisions.Load())
	}
	if fmt.Sprint(out.Routing.Providers) != "[exa]" {
		t.Fatalf("api_search must fall to its next usable provider, got %+v", out.Routing)
	}
}

// TestDecisionOutputIsRebuiltFromConfig: the reported model and the probability
// map end up in client responses and the request log, so neither may be copied
// from the upstream. Only the configured model name and the candidate labels
// the service itself defined survive.
func TestDecisionOutputIsRebuiltFromConfig(t *testing.T) {
	choice, confidence := "api_search", 0.8
	resp := decisionResponse{
		Model: "<img src=x onerror=alert(1)>",
		Answers: map[string]decisionAnswer{"route": {
			Type:          "choice",
			Choice:        &choice,
			Confidence:    &confidence,
			Probabilities: map[string]float64{"api_search": 0.8, "injected_label": 0.15, "tavily": 0.05},
		}},
	}
	candidates := []routeCandidate{{Label: "api_search", Providers: []string{"tavily"}, MaxResults: 8}}
	routing, err := applyDecision(resp, candidates, "drex-latest")
	if err != nil {
		t.Fatal(err)
	}
	if routing.Model != "drex-latest" {
		t.Fatalf("model must come from configuration, got %q", routing.Model)
	}
	if len(routing.Probabilities) != 1 || routing.Probabilities["api_search"] != 0.8 {
		t.Fatalf("probabilities must be restricted to candidate labels, got %v", routing.Probabilities)
	}
}

// TestFallbackKeepsCallerMaxResults: the reported count must describe the
// request that ran, on the fallback path too.
func TestFallbackKeepsCallerMaxResults(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(tavilyMock(1))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go","max_results":3}`)
	if w.Code != 200 {
		t.Fatalf("search failed: %d %s", w.Code, w.Body)
	}
	var out SearchOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !out.Routing.Degraded {
		t.Fatalf("expected the degraded fallback, got %+v", out.Routing)
	}
	if out.Routing.MaxResults != 3 {
		t.Fatalf("routing.max_results must keep the caller's value, got %d", out.Routing.MaxResults)
	}
	if len(out.Results) > 3 {
		t.Fatalf("results must respect max_results, got %d", len(out.Results))
	}
}

// TestRouteExplainHonoursExplicitProviders: the explain endpoint describes the
// request that would actually run instead of ignoring the provider list.
func TestRouteExplainHonoursExplicitProviders(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(tavilyMock(1))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var decisions atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		decisions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("web_general", 0.9, nil, 0.9))
	})
	w := call(a, http.MethodPost, "/v1/route", a.clientToken, `{"query":"Go","providers":["tavily"],"max_results":3}`)
	if w.Code != 200 {
		t.Fatalf("route explain failed: %d %s", w.Code, w.Body)
	}
	var out struct {
		Routing   Routing  `json:"routing"`
		Providers []string `json:"providers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Routing.Source != "explicit" || fmt.Sprint(out.Providers) != "[tavily]" {
		t.Fatalf("explicit providers must be reported, got %+v (%v)", out.Routing, out.Providers)
	}
	if out.Routing.MaxResults != 3 {
		t.Fatalf("routing.max_results must keep the caller's value, got %d", out.Routing.MaxResults)
	}
	if decisions.Load() != 0 {
		t.Fatalf("an explicit list must not consult the model, got %d calls", decisions.Load())
	}
}

// TestSearchCacheHitKeepsRouting: a cached search result must still explain the
// path it came from, and must not buy a second decision.
func TestSearchCacheHitKeepsRouting(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(tavilyMock(1))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var decisions atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		decisions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("web_general", 0.92, nil, 1.1))
	})
	var second SearchOutput
	for i := 0; i < 2; i++ {
		w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server"}`)
		if w.Code != 200 {
			t.Fatalf("search %d failed: %d %s", i, w.Code, w.Body)
		}
		if err := json.Unmarshal(w.Body.Bytes(), &second); err != nil {
			t.Fatal(err)
		}
	}
	if !second.CacheHit {
		t.Fatal("the second identical search must be served from the result cache")
	}
	if second.Routing.Source != "decision_model" || second.Routing.Route != "web_general" || second.Routing.Model == "" {
		t.Fatalf("a cached result must still carry its routing decision: %+v", second.Routing)
	}
	if decisions.Load() != 1 {
		t.Fatalf("a cache hit must not buy a second decision, got %d", decisions.Load())
	}
}

// TestEnabledProviderWithoutKeyIsStillAttempted pins the pre-feature fan-out:
// "no providers given" means every ENABLED provider, and one that cannot run is
// reported instead of being dropped from the response.
func TestEnabledProviderWithoutKeyIsStillAttempted(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "zhihu")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	// zhihu is enabled but has no key, exactly like a provider awaiting setup.
	w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server"}`)
	if w.Code != 200 {
		t.Fatalf("search failed: %d %s", w.Code, w.Body)
	}
	var out SearchOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(out.Routing.Providers) != "[bing zhihu]" {
		t.Fatalf("fan-out must keep every enabled provider, got %v", out.Routing.Providers)
	}
	seen := false
	for _, attempt := range out.Attempts {
		if attempt.Provider == "zhihu" && attempt.Error != "" {
			seen = true
		}
	}
	if !seen {
		t.Fatalf("a provider that cannot run must appear in attempts: %+v", out.Attempts)
	}
	if len(out.Results) == 0 {
		t.Fatal("the working provider must still return results")
	}
	// When nothing enabled can run, the request still fails the way it always
	// did: 502 with the attempts, not a 400 about configuration.
	onlyProviders(t, a, "zhihu")
	if w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server"}`); w.Code != 502 {
		t.Fatalf("expected 502 with attempts, got %d %s", w.Code, w.Body)
	}
}

// TestDecisionProviderIsNotASearchSource: the router is reported under routing
// and refused as a provider id, so it can never be fused into results.
func TestDecisionProviderIsNotASearchSource(t *testing.T) {
	a := testApp(t)
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("web_general", 0.9, nil, 0.9))
	})
	w := call(a, http.MethodGet, "/v1/capabilities", a.clientToken, "")
	var caps struct {
		Providers []Provider `json:"providers"`
		Routing   struct {
			Provider  string `json:"provider"`
			Available bool   `json:"available"`
			Routes    []struct {
				Route string `json:"route"`
			} `json:"routes"`
		} `json:"routing"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &caps); err != nil {
		t.Fatal(err)
	}
	for _, p := range caps.Providers {
		if p.Kind == "decision" {
			t.Fatalf("capabilities must not list the decision provider as a search source: %+v", p)
		}
	}
	if !caps.Routing.Available || caps.Routing.Provider != "router" || len(caps.Routing.Routes) == 0 {
		t.Fatalf("routing block missing or wrong: %+v", caps.Routing)
	}
	// Requesting it as a provider is an error, not a silent no-op.
	if w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go","providers":["router"]}`); w.Code == 200 {
		t.Fatalf("router must not be selectable as a search provider: %s", w.Body)
	}
}

// TestRouteExplainEndpointReturnsDecisionWithoutSearching: the explain endpoint
// must not spend provider calls, which is what makes it safe to use for debugging.
func TestRouteExplainEndpointReturnsDecisionWithoutSearching(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	var bingHits, tavilyHits atomic.Int64
	bing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bingHits.Add(1)
		rssMock("Bing hit", "https://go.dev/doc/")(w, r)
	}))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tavilyHits.Add(1)
		tavilyMock(1)(w, r)
	}))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, drexAnswer("web_general", 0.93, map[string]float64{"web_general": 0.93, "api_search": 0.07}, 0.4))
	})
	w := call(a, http.MethodPost, "/v1/route", a.clientToken, `{"query":"最新 Go 版本发布说明"}`)
	if w.Code != 200 {
		t.Fatalf("route explain failed: %d %s", w.Code, w.Body)
	}
	var out struct {
		Routing    Routing  `json:"routing"`
		Providers  []string `json:"providers"`
		Candidates []struct {
			Route string `json:"route"`
		} `json:"candidates"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.Routing.Route != "web_general" || out.Routing.Source != "decision_model" {
		t.Fatalf("unexpected routing: %+v", out.Routing)
	}
	if fmt.Sprint(out.Providers) != "[bing]" {
		t.Fatalf("providers = %v", out.Providers)
	}
	if bingHits.Load() != 0 || tavilyHits.Load() != 0 {
		t.Fatalf("explain must not run a search: bing=%d tavily=%d", bingHits.Load(), tavilyHits.Load())
	}
}

// TestDecisionKeyDisabledOn401: a revoked decision key must stop being used,
// matching every other provider, instead of being retried forever.
func TestDecisionKeyDisabledOn401(t *testing.T) {
	a := testApp(t)
	onlyProviders(t, a, "bing", "tavily")
	bing := httptest.NewServer(rssMock("Bing hit", "https://go.dev/doc/"))
	t.Cleanup(bing.Close)
	tav := httptest.NewServer(tavilyMock(1))
	t.Cleanup(tav.Close)
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='bing'`, bing.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.db.Exec(`UPDATE providers SET base_url=? WHERE id='tavily'`, tav.URL); err != nil {
		t.Fatal(err)
	}
	if _, err := a.addKey("tavily", "main", "tavily-key", 1, 2); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	enableRouter(t, a, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, `{"error":{"type":"authentication_error"}}`, http.StatusUnauthorized)
	})
	if w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server"}`); w.Code != 200 {
		t.Fatalf("search must degrade, not fail: %d %s", w.Code, w.Body)
	}
	keys, err := a.keys("router")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Enabled {
		t.Fatalf("401 must disable the decision key: %+v", keys)
	}
	before := calls.Load()
	if w := call(a, http.MethodPost, "/v1/search", a.clientToken, `{"query":"Go HTTP server 2"}`); w.Code != 200 {
		t.Fatalf("second search must degrade: %d %s", w.Code, w.Body)
	}
	if calls.Load() != before {
		t.Fatalf("a disabled key must not be called again: %d -> %d", before, calls.Load())
	}
}
