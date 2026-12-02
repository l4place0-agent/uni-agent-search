package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The decision model is an external classifier (Nace Drex POST /v1/systemone).
// It answers named questions about one `state` and returns a calibrated
// probability per answer. This service asks one `choice` question over the
// routes it can actually run right now, plus one `score` question about how
// much evidence the request needs.
//
// The model never decides which provider IDs to call. It picks a label from a
// candidate set built from the current configuration, and routeProfiles owns
// the label -> provider mapping. A response naming anything else is discarded,
// not followed: model output is untrusted input, not a configuration channel.

// routerMinConfidence is the probability below which the choice is treated as
// "no clear path". Falling back to every enabled provider is deliberately the
// safe direction: a wrong narrow route silently loses sources, while a broad
// route only costs a little latency.
const routerMinConfidence = 0.40

// routerTimeoutCap bounds the decision call. The router runs before retrieval,
// so an unreachable model must never be able to consume the search deadline:
// the cap keeps a misconfigured timeout_seconds from starving the providers.
const routerTimeoutCap = 10 * time.Second

// Router key attempts mirror providerSearch: rotate a key at most this often
// before giving up and letting the search run on the fallback route.
const routerTries = 3

// Routing reports which path a request took and why. It is returned on every
// search so a caller can tell an automatic narrow route from an explicit one.
type Routing struct {
	Source        string             `json:"source"`
	Model         string             `json:"model,omitempty"`
	Route         string             `json:"route,omitempty"`
	Providers     []string           `json:"providers"`
	MaxResults    int                `json:"max_results"`
	Confidence    float64            `json:"confidence,omitempty"`
	Probabilities map[string]float64 `json:"probabilities,omitempty"`
	DepthScore    *float64           `json:"depth_score,omitempty"`
	ElapsedMS     int64              `json:"elapsed_ms,omitempty"`
	Degraded      bool               `json:"degraded"`
	Reason        string             `json:"reason,omitempty"`
	// Attempts records the decision-model calls, including a failure that was
	// absorbed by the fallback. Without it a degraded route looks like a
	// deliberate one.
	Attempts []Attempt `json:"attempts,omitempty"`
}

// routeCacheEntry is a cached decision. The epoch fences a decision made under
// an older configuration, the same way cacheEntry does for search results.
type routeCacheEntry struct {
	routing Routing
	epoch   uint64
	expires time.Time
}

// routeProfile is one retrievable path. Kinds are listed most-specific first,
// so a profile stays a small deliberate set instead of "everything enabled".
type routeProfile struct {
	Label       string
	Description string
	Kinds       []string
	MaxResults  int
}

// routeProfiles is the only place that maps a decision to providers. Keeping it
// a table rather than prompt text means a request's route can be audited and
// tested without calling the model.
var routeProfiles = []routeProfile{
	{Label: "web_general", Description: "general web search for an everyday question, broad consumer pages", Kinds: []string{"bing", "duckduckgo", "searxng"}, MaxResults: 8},
	{Label: "api_search", Description: "high-quality ranked results for factual research and comparisons", Kinds: []string{"tavily", "brave", "exa"}, MaxResults: 8},
	{Label: "cn_ecosystem", Description: "Chinese-language or China-region content: Q&A, forums, domestic sites", Kinds: []string{"zhihu", "doubao", "bing"}, MaxResults: 8},
	{Label: "social_realtime", Description: "very recent events, announcements or social posts where recency dominates", Kinds: []string{"xai", "grok-compatible", "brave"}, MaxResults: 8},
	{Label: "research_deep", Description: "papers, long reports and evidence that needs several independent sources", Kinds: []string{"exa", "tavily", "xai"}, MaxResults: 12},
	{Label: "keyless_only", Description: "cheapest path: only providers that need no API key", Kinds: []string{"bing", "duckduckgo", "searxng"}, MaxResults: 8},
}

// routeCandidate is a routeProfile resolved against what is usable now.
type routeCandidate struct {
	Label       string
	Description string
	Providers   []string
	MaxResults  int
}

// decisionAnswer is one entry of the Drex `answers` object. Pointers separate
// "field absent" from a legitimate zero, because a missing choice must fail
// closed instead of silently reading as the empty label.
type decisionAnswer struct {
	Type          string             `json:"type"`
	Noul          *float64           `json:"noul"`
	Choice        *string            `json:"choice"`
	Confidence    *float64           `json:"confidence"`
	Probabilities map[string]float64 `json:"probabilities"`
	Score         *float64           `json:"score"`
}

type decisionResponse struct {
	Model   string                    `json:"model"`
	Answers map[string]decisionAnswer `json:"answers"`
	Usage   struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	EvaluationTimeMS float64 `json:"evaluation_time_ms"`
	RequestID        string  `json:"request_id"`
	Error            *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

// routerConfig returns the decision provider and whether it is configured well
// enough to call. Not configured is the normal state of a fresh install: the
// service then behaves exactly as before, using every enabled provider. An empty
// model name would spend every search on a request Drex rejects, so it counts as
// not configured.
func routerConfig(providers []Provider) (Provider, bool) {
	for _, p := range providers {
		if p.Kind == "decision" {
			return p, p.Enabled && strings.TrimSpace(p.BaseURL) != "" && strings.TrimSpace(p.Model) != ""
		}
	}
	return Provider{}, false
}

// usableProviders reports which provider IDs can serve a request now: enabled
// and either keyless or holding at least one enabled key that is not cooling
// down. It makes the candidate set honest, because a route naming an unusable
// provider would spend the request on a guaranteed failure.
func (a *App) usableProviders(providers []Provider) (map[string]bool, error) {
	usable := map[string]bool{}
	now := time.Now().Unix()
	for _, p := range providers {
		if !p.Enabled || p.Kind == "decision" {
			continue
		}
		if keyless(p.Kind) {
			usable[p.ID] = true
			continue
		}
		keys, err := a.keys(p.ID)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			if k.Enabled && k.CooldownUntil <= now {
				usable[p.ID] = true
				break
			}
		}
	}
	return usable, nil
}

// routeCandidates resolves every profile against the usable set, walking
// providers in configuration order so the same configuration always produces
// the same candidate sets (a map iteration would shuffle them).
func routeCandidates(providers []Provider, usable map[string]bool) []routeCandidate {
	out := []routeCandidate{}
	for _, rp := range routeProfiles {
		ids := []string{}
		for _, kind := range rp.Kinds {
			for _, p := range providers {
				if p.Kind == kind && usable[p.ID] {
					ids = append(ids, p.ID)
				}
			}
		}
		if len(ids) > 0 {
			out = append(out, routeCandidate{Label: rp.Label, Description: rp.Description, Providers: ids, MaxResults: rp.MaxResults})
		}
	}
	return out
}

// distinctRouteSets counts how many different provider sets the candidates
// offer. Two labels describing the same set are not a choice.
func distinctRouteSets(candidates []routeCandidate) int {
	seen := map[string]bool{}
	for _, c := range candidates {
		sorted := append([]string{}, c.Providers...)
		sort.Strings(sorted)
		seen[strings.Join(sorted, ",")] = true
	}
	return len(seen)
}

// detectLanguage is a coarse hint for the model, not a locale detector: it only
// answers "is this request mostly written in CJK characters".
func detectLanguage(q string) string {
	total, cjk := 0, 0
	for _, r := range q {
		if unicode.IsSpace(r) {
			continue
		}
		total++
		if unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul) {
			cjk++
		}
	}
	if total > 0 && cjk*5 >= total {
		return "cjk"
	}
	return "other"
}

// decisionPayload builds the Drex request. The query travels in `state`
// verbatim: a route decision must not change the retrieval terms, so nothing
// here rewrites, trims or expands the caller's query.
func decisionPayload(model string, in SearchInput, candidates []routeCandidate) ([]byte, error) {
	criteria := map[string]any{}
	for _, c := range candidates {
		criteria[c.Label] = c.Description
	}
	state := map[string]any{
		"query":                 in.Query,
		"language":              detectLanguage(in.Query),
		"requested_max_results": in.MaxResults,
		"include_domains":       in.IncludeDomains,
		"exclude_domains":       in.ExcludeDomains,
	}
	body := map[string]any{
		"model": model,
		"state": state,
		"questions": map[string]any{
			"route": map[string]any{
				"type":         "choice",
				"instructions": "Which retrieval path should serve this search request?",
				"criteria":     criteria,
			},
			"depth": map[string]any{
				"type":         "score",
				"instructions": "How much evidence does answering this request need?",
				"criteria":     []string{"one authoritative fact", "a few independent sources", "broad coverage across many sites"},
			},
		},
	}
	return json.Marshal(body)
}

// decisionError converts a non-2xx Drex response into the shared key-pool
// vocabulary. The distinctions matter: a bad key must be disabled, an exhausted
// account is a long cooldown on an otherwise valid key, and a 422 is this
// service's own malformed request, which must not burn the credential.
func decisionError(status int, header http.Header) error {
	switch status {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden:
		return upstreamError{status: status, retry: retryUntil(header.Get("Retry-After"))}
	case http.StatusPaymentRequired:
		// insufficient_credit / payment_required: account state, not a bad key.
		// Park for a day instead of retrying a request the account cannot fund.
		return upstreamError{status: status, retry: time.Now().Add(24 * time.Hour).Unix()}
	case http.StatusUnprocessableEntity:
		// Our own malformed body. Not retryable, and the key stays valid.
		return upstreamError{status: status}
	case http.StatusTooManyRequests, http.StatusServiceUnavailable, 529:
		return upstreamError{status: status, retry: retryUntil(header.Get("Retry-After"))}
	default:
		return upstreamError{status: status, retry: retryUntil("")}
	}
}

// requestDecision performs one HTTP call with a leased key. It never mutates
// key state; the caller releases with the returned error.
func (a *App) requestDecision(ctx context.Context, p Provider, key string, payload []byte) (decisionResponse, error) {
	var out decisionResponse
	u, err := validURL(p.BaseURL)
	if err != nil {
		return out, err
	}
	u.Path = endpointPath(u.Path, "/v1/systemone")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(payload))
	if err != nil {
		return out, errors.New("invalid decision endpoint")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "UniAgentSearch/"+Version)
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := a.client.upstream.Do(req)
	if err != nil {
		return out, upstreamError{}
	}
	defer res.Body.Close()
	body, err := readBody(res.Body, 4<<20)
	if err != nil {
		return out, errors.New("decision response too large or unreadable")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return out, decisionError(res.StatusCode, res.Header)
	}
	if err = json.Unmarshal(body, &out); err != nil {
		return out, errors.New("invalid decision response")
	}
	if out.Error != nil {
		return out, errors.New("decision service returned an error")
	}
	return out, nil
}

// decide calls the decision model with key rotation, mirroring providerSearch,
// and returns its answers plus attempts for the operation log.
func (a *App) decide(ctx context.Context, p Provider, payload []byte) (decisionResponse, []Attempt, error) {
	// Hard sub-budget: whichever is smaller, the configured timeout (capped) or
	// half of what is left before the search deadline. Retrieval must keep the
	// rest.
	budget := time.Duration(p.Timeout) * time.Second
	if budget <= 0 || budget > routerTimeoutCap {
		budget = routerTimeoutCap
	}
	if deadline, ok := ctx.Deadline(); ok {
		if remaining := time.Until(deadline) / 2; remaining < budget {
			budget = remaining
		}
	}
	if budget <= 0 {
		budget = time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	attempts := []Attempt{}
	excluded := map[int64]bool{}
	for tries := 0; tries < routerTries; tries++ {
		start := time.Now()
		k, err := a.acquire(p.ID, excluded)
		if err != nil {
			attempts = append(attempts, Attempt{Provider: p.ID, Error: err.Error()})
			if errors.Is(err, errStorage) {
				return decisionResponse{}, attempts, err
			}
			break
		}
		excluded[k.ID] = true
		resp, err := a.requestDecision(ctx, p, k.secret, payload)
		outcome := classifyProviderOutcome(err, time.Now())
		attempt := Attempt{Provider: p.ID, KeyID: k.ID, OK: err == nil, Elapsed: time.Since(start).Milliseconds(), Count: len(resp.Answers), Error: outcome.reason}
		if err != nil {
			a.metrics.UpstreamFailures.Add(1)
		}
		if releaseErr := a.release(k, outcome.status, outcome.cooldown, outcome.reason); releaseErr != nil {
			attempt.OK, attempt.Error = false, releaseErr.Error()
			attempts = append(attempts, attempt)
			return decisionResponse{}, attempts, releaseErr
		}
		attempts = append(attempts, attempt)
		if err == nil {
			return resp, attempts, nil
		}
		if !outcome.retry || ctx.Err() != nil {
			break
		}
	}
	return decisionResponse{}, attempts, errors.New("decision model unavailable")
}

// applyDecision validates the model's answer against the candidate set and
// turns it into a Routing. Every rejection carries a fixed reason string, and
// the response is rebuilt rather than copied: neither the model name nor the
// probability map is trusted, because both are written into client responses and
// the request log.
func applyDecision(resp decisionResponse, candidates []routeCandidate, model string) (Routing, error) {
	ans, ok := resp.Answers["route"]
	if !ok || ans.Type != "choice" {
		return Routing{}, errors.New("decision model returned no route answer")
	}
	if ans.Choice == nil {
		return Routing{}, errors.New("decision model returned no route choice")
	}
	var chosen *routeCandidate
	for i := range candidates {
		if candidates[i].Label == *ans.Choice {
			chosen = &candidates[i]
			break
		}
	}
	if chosen == nil {
		return Routing{}, errors.New("decision model returned a route outside the candidate set")
	}
	// Keep only the candidate labels the model was actually asked about. The
	// map is client-visible and persisted, so its key set must not be whatever
	// an upstream relay chose to send.
	probabilities := map[string]float64{}
	for _, c := range candidates {
		if v, ok := ans.Probabilities[c.Label]; ok {
			probabilities[c.Label] = v
		}
	}
	confidence := 0.0
	if ans.Confidence != nil {
		confidence = *ans.Confidence
	} else {
		for _, p := range probabilities {
			if p > confidence {
				confidence = p
			}
		}
	}
	if len(probabilities) == 0 {
		probabilities = nil
	}
	// The reported model is the one this service configured, never the string an
	// upstream returned.
	routing := Routing{Source: "decision_model", Model: model, Route: chosen.Label, Providers: append([]string{}, chosen.Providers...), MaxResults: chosen.MaxResults, Confidence: confidence, Probabilities: probabilities}
	if depth, ok := resp.Answers["depth"]; ok && depth.Type == "score" && depth.Score != nil {
		score := *depth.Score
		routing.DepthScore = &score
		switch {
		case score >= 1.5:
			routing.MaxResults = max(routing.MaxResults, 12)
		case score < 0.75:
			routing.MaxResults = min(routing.MaxResults, 8)
		}
	}
	return routing, nil
}

// usableIDs and byID keep planRoute readable: the selected set is always
// derived from the provider list, never from model-supplied IDs.
func usableIDs(providers []Provider, usable map[string]bool) []Provider {
	out := []Provider{}
	for _, p := range providers {
		if usable[p.ID] {
			out = append(out, p)
		}
	}
	return out
}

func providerIDs(providers []Provider) []string {
	ids := make([]string, 0, len(providers))
	for _, p := range providers {
		ids = append(ids, p.ID)
	}
	return ids
}

// providersForIDs keeps configuration order and drops anything unknown, so a
// decision can narrow the set but never introduce a provider.
func providersForIDs(providers []Provider, ids []string) []Provider {
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	out := []Provider{}
	for _, p := range providers {
		if want[p.ID] {
			out = append(out, p)
		}
	}
	return out
}

// planRoute decides the provider set for one request. It is the single place
// where a request becomes a path, which keeps the fallbacks auditable:
//
//   - an explicit provider list is resolved by the caller and never reaches here;
//   - `route: "all"` keeps the legacy behaviour;
//   - otherwise the decision model is asked, and any failure (not configured,
//     unreachable, malformed, unknown label, low confidence) degrades to every
//     enabled provider with the reason recorded.
func (a *App) planRoute(ctx context.Context, in SearchInput, providers []Provider) (Routing, []Provider, error) {
	// Snapshot the epoch before any decision is made, so a decision that spans an
	// invalidate() cannot be stored under the newer configuration.
	a.cacheMu.Lock()
	startEpoch := a.cacheEpoch
	a.cacheMu.Unlock()
	searchable := []Provider{}
	enabled := []Provider{}
	for _, p := range providers {
		if p.Kind == "decision" {
			continue
		}
		searchable = append(searchable, p)
		if p.Enabled {
			enabled = append(enabled, p)
		}
	}
	// The fallback is the pre-feature behaviour, kept exactly: every ENABLED
	// provider, including one whose keys are cooling down or missing. Dropping
	// those would remove its attempt and its warning from the response, which is
	// the one thing this feature must not change for installations that never
	// enable it.
	fallbackRoute := func(reason string) (Routing, []Provider) {
		maxResults := in.MaxResults
		if maxResults == 0 {
			maxResults = 8
		}
		return Routing{Source: "default", Providers: providerIDs(enabled), MaxResults: maxResults, Degraded: reason != "", Reason: reason}, enabled
	}
	router, configured := routerConfig(providers)
	if !configured || in.Route == "all" {
		routing, selected := fallbackRoute("")
		return routing, selected, nil
	}
	if len(enabled) == 0 {
		return Routing{}, nil, errors.New("no enabled providers")
	}
	usable, err := a.usableProviders(providers)
	if err != nil {
		return Routing{}, nil, err
	}
	candidates := routeCandidates(searchable, usable)
	// One candidate, or several labels that all name the same provider set, is
	// not a decision: asking the model would add latency and a bill for an
	// answer that has no alternative. This is not a degradation, so it is not
	// reported as one.
	if len(candidates) < 2 || distinctRouteSets(candidates) < 2 {
		routing, selected := fallbackRoute("")
		return routing, selected, nil
	}
	// The decision cache is intentionally independent of `no_cache`, which
	// documents the *search result* cache: forcing a search to re-run must not
	// also buy a second decision. Configuration changes clear decisions through
	// invalidate(), and `route: "all"` bypasses routing entirely.
	if cached, ok := a.cachedRoute(in, candidates); ok {
		// The cached route was chosen under the same configuration epoch, but a
		// key may have entered cooldown since. Never run a provider that is no
		// longer usable, and say so when part of the path dropped out: a silently
		// narrower path is the failure mode this feature must avoid.
		selected := usableIDs(providersForIDs(searchable, cached.Providers), usable)
		switch {
		case len(selected) == len(cached.Providers) && len(selected) > 0:
			return cached, selected, nil
		case len(selected) > 0:
			cached.Providers = providerIDs(selected)
			cached.Degraded = true
			cached.Reason = "part of the cached route is unavailable"
			return cached, selected, nil
		}
	}
	payload, err := decisionPayload(router.Model, in, candidates)
	if err != nil {
		routing, selected := fallbackRoute("decision request could not be built")
		return routing, selected, nil
	}
	start := time.Now()
	resp, attempts, err := a.decide(ctx, router, payload)
	if err != nil {
		if errors.Is(err, errStorage) {
			return Routing{}, nil, err
		}
		routing, selected := fallbackRoute("decision model unavailable")
		routing.ElapsedMS = time.Since(start).Milliseconds()
		routing.Attempts = attempts
		return routing, selected, nil
	}
	routing, err := applyDecision(resp, candidates, router.Model)
	if err != nil {
		degraded, selected := fallbackRoute("decision model returned an unusable answer")
		degraded.ElapsedMS = time.Since(start).Milliseconds()
		degraded.Attempts = attempts
		return degraded, selected, nil
	}
	routing.ElapsedMS = time.Since(start).Milliseconds()
	routing.Attempts = attempts
	if routing.Confidence < routerMinConfidence {
		degraded, selected := fallbackRoute("low confidence")
		degraded.ElapsedMS = routing.ElapsedMS
		degraded.Attempts = attempts
		degraded.Probabilities = routing.Probabilities
		return degraded, selected, nil
	}
	if in.MaxResults > 0 {
		routing.MaxResults = in.MaxResults
	}
	// Defense in depth: the candidate set was built from the usable map, but a
	// direct intersection costs nothing and keeps the invariant local.
	selected := providersForIDs(searchable, routing.Providers)
	usableSelected := usableIDs(selected, usable)
	if len(usableSelected) == 0 {
		degraded, all := fallbackRoute("no usable provider for the chosen route")
		degraded.ElapsedMS = routing.ElapsedMS
		degraded.Attempts = attempts
		return degraded, all, nil
	}
	// Report the path in the same order for fresh and cached decisions.
	routing.Providers = providerIDs(usableSelected)
	a.storeRoute(in, candidates, routing, startEpoch)
	return routing, usableSelected, nil
}

// routeCacheKey separates decisions that must not be shared: a different query,
// domain filter or availability signature can legitimately route differently.
func routeCacheKey(in SearchInput, candidates []routeCandidate) string {
	labels := make([]string, 0, len(candidates))
	sets := make([]string, 0, len(candidates))
	for _, c := range candidates {
		labels = append(labels, c.Label)
		sets = append(sets, strings.Join(c.Providers, ","))
	}
	b, _ := json.Marshal(map[string]any{
		"query":   in.Query,
		"include": in.IncludeDomains,
		"exclude": in.ExcludeDomains,
		"max":     in.MaxResults,
		"labels":  labels,
		"sets":    sets,
	})
	return string(b)
}

// cachedRoute returns a previous decision while it is still valid and belongs to
// the current configuration epoch. Routing is billed per request, so identical
// repeated queries must not each pay for a decision.
func (a *App) cachedRoute(in SearchInput, candidates []routeCandidate) (Routing, bool) {
	key := routeCacheKey(in, candidates)
	a.cacheMu.Lock()
	entry, ok := a.routeCache[key]
	epoch := a.cacheEpoch
	a.cacheMu.Unlock()
	if !ok || entry.epoch != epoch || !time.Now().Before(entry.expires) {
		return Routing{}, false
	}
	out := entry.routing
	out.ElapsedMS = 0
	return out, true
}

func (a *App) storeRoute(in SearchInput, candidates []routeCandidate, routing Routing, epoch uint64) {
	key := routeCacheKey(in, candidates)
	a.cacheMu.Lock()
	defer a.cacheMu.Unlock()
	// A decision computed under an older configuration must not be stamped with
	// the newer epoch: that would keep a stale path alive for five minutes after
	// the change that invalidated it.
	if epoch != a.cacheEpoch {
		return
	}
	if len(a.routeCache) >= 200 {
		a.routeCache = map[string]routeCacheEntry{}
	}
	a.routeCache[key] = routeCacheEntry{routing: routing, epoch: epoch, expires: time.Now().Add(5 * time.Minute)}
}

// resolveExplicit applies a caller-supplied provider list. It is shared by
// search and route explanation so both reject the same requests identically.
func resolveExplicit(providers []Provider, ids []string) ([]Provider, error) {
	requested := map[string]bool{}
	for _, id := range ids {
		requested[id] = true
	}
	selected := []Provider{}
	for _, p := range providers {
		if p.Enabled && requested[p.ID] {
			selected = append(selected, p)
			delete(requested, p.ID)
		}
	}
	if len(requested) > 0 {
		return nil, errors.New("requested provider is unknown or disabled")
	}
	if len(selected) == 0 {
		return nil, errors.New("no enabled providers")
	}
	return selected, nil
}

// routerStatus describes the decision model for /v1/capabilities: availability
// and the routes that would currently be offered, without calling the model.
func (a *App) routerStatus(providers []Provider) map[string]any {
	router, configured := routerConfig(providers)
	usable, err := a.usableProviders(providers)
	if err != nil {
		return map[string]any{"available": false, "reason": "storage unavailable"}
	}
	searchable := []Provider{}
	for _, p := range providers {
		if p.Kind != "decision" {
			searchable = append(searchable, p)
		}
	}
	routes := []map[string]any{}
	for _, c := range routeCandidates(searchable, usable) {
		routes = append(routes, map[string]any{"route": c.Label, "description": c.Description, "providers": c.Providers})
	}
	return map[string]any{
		"provider":  router.ID,
		"available": configured,
		"model":     router.Model,
		"routes":    routes,
		"fallback":  "every enabled provider",
		"notice":    "the decision model picks a route label from these candidates; it never selects provider IDs",
	}
}

// explainRoute is the read-only form used by POST /v1/route: it returns the
// decision and the candidate set without running a search. An explicit provider
// list is answered directly instead of being ignored, so the explanation always
// describes the request that would actually run.
func (a *App) explainRoute(ctx context.Context, in SearchInput) (map[string]any, error) {
	a.cacheMu.Lock()
	providers, err := a.providers()
	a.cacheMu.Unlock()
	if err != nil {
		return nil, err
	}
	usable, err := a.usableProviders(providers)
	if err != nil {
		return nil, err
	}
	searchable := []Provider{}
	for _, p := range providers {
		if p.Kind != "decision" {
			searchable = append(searchable, p)
		}
	}
	candidateList := []map[string]any{}
	for _, c := range routeCandidates(searchable, usable) {
		candidateList = append(candidateList, map[string]any{"route": c.Label, "description": c.Description, "providers": c.Providers, "max_results": c.MaxResults})
	}
	var routing Routing
	var selected []Provider
	if len(in.Providers) > 0 {
		selected, err = resolveExplicit(searchable, in.Providers)
		if err != nil {
			return nil, err
		}
		effective := in.MaxResults
		if effective == 0 {
			effective = 8
		}
		routing = Routing{Source: "explicit", Providers: providerIDs(selected), MaxResults: effective}
	} else {
		routing, selected, err = a.planRoute(ctx, in, providers)
		if err != nil {
			return nil, err
		}
	}
	return map[string]any{
		"routing":      routing,
		"providers":    providerIDs(selected),
		"candidates":   candidateList,
		"router":       a.routerStatus(providers),
		"notice":       "a route is a retrieval path, not a judgement about whether any result is true",
		"explain_only": true,
	}, nil
}

// decisionSelfTest powers the admin "test" action for the decision provider: it
// runs one real classification so a bad key or model id shows up in the panel
// instead of waiting for a live search to degrade.
func (a *App) decisionSelfTest(ctx context.Context, p Provider) ([]Attempt, error) {
	candidates := []routeCandidate{}
	for _, rp := range routeProfiles {
		candidates = append(candidates, routeCandidate{Label: rp.Label, Description: rp.Description, Providers: rp.Kinds, MaxResults: rp.MaxResults})
	}
	in := SearchInput{Query: "Go programming language documentation", MaxResults: 8}
	payload, err := decisionPayload(p.Model, in, candidates)
	if err != nil {
		return nil, err
	}
	_, attempts, err := a.decide(ctx, p, payload)
	return attempts, err
}

// validateRouteMode keeps route and providers mutually exclusive. Silently
// preferring one would change the retrieval set without saying so.
func validateRouteMode(in SearchInput) error {
	switch in.Route {
	case "", "auto", "all":
	default:
		return fmt.Errorf("route must be \"auto\" or \"all\"")
	}
	if in.Route != "" && len(in.Providers) > 0 {
		return errors.New("providers and route cannot be combined")
	}
	return nil
}

// validateRouteInput is shared by search and route explanation so both reject
// the same requests with the same messages. max_results 0 is valid here: it
// means the route chooses.
func validateRouteInput(in *SearchInput) error {
	in.Query = strings.TrimSpace(in.Query)
	if in.Query == "" || utf8.RuneCountInString(in.Query) > 2000 {
		return errors.New("query must contain 1–2000 characters")
	}
	if err := validateRouteMode(*in); err != nil {
		return err
	}
	if in.MaxResults < 0 || in.MaxResults > 20 {
		return errors.New("max_results must be 1–20")
	}
	if len(in.IncludeDomains) > 20 || len(in.ExcludeDomains) > 20 {
		return errors.New("at most 20 domains per filter")
	}
	return nil
}
