package app

import (
	"context"
	"errors"
	"time"
)

// A configuration change or manual clear separates even identical queries.
type searchKey struct {
	epoch    uint64
	identity string
}

type searchCall struct {
	done      chan struct{}
	out       SearchOutput
	err       error
	completed bool
}

// cachedSearch elects one caller for a cold key under the same mutex as
// cache lookup. Network work stays in that caller, so shutdown never leaves
// a detached search using a closed database.
func (a *App) cachedSearch(ctx context.Context, key searchKey, refresh bool, load func() (SearchOutput, error)) (SearchOutput, error) {
	// Forced refreshes still update the cache, but never wait on another search.
	if refresh {
		return a.fillSearchCache(ctx, key, load)
	}
	for {
		if err := ctx.Err(); err != nil {
			return SearchOutput{}, err
		}
		if a.poolFault.Load() {
			return SearchOutput{}, errStorage
		}
		a.cacheMu.Lock()
		if entry, ok := a.cache[key.identity]; ok && key.epoch == a.cacheEpoch && time.Now().Before(entry.expires) {
			a.cacheMu.Unlock()
			out := entry.value
			out.CacheHit = true
			return out, nil
		}
		if active := a.pending[key]; active != nil {
			a.cacheMu.Unlock()
			select {
			case <-ctx.Done():
				return SearchOutput{}, ctx.Err()
			case <-active.done:
				if err := ctx.Err(); err != nil {
					return SearchOutput{}, err
				}
				// A cancelled leader cannot decide the fate of other callers.
				// Only live waiters compete to replace it.
				if !active.completed {
					continue
				}
				return active.out, active.err
			}
		}
		if a.pending == nil {
			a.pending = make(map[searchKey]*searchCall)
		}
		call := &searchCall{done: make(chan struct{})}
		a.pending[key] = call
		a.cacheMu.Unlock()
		defer func() {
			a.cacheMu.Lock()
			delete(a.pending, key)
			close(call.done)
			a.cacheMu.Unlock()
		}()
		call.out, call.err = a.fillSearchCache(ctx, key, load)
		call.completed = !errors.Is(call.err, context.Canceled) && !errors.Is(call.err, context.DeadlineExceeded)
		return call.out, call.err
	}
}

func (a *App) fillSearchCache(ctx context.Context, key searchKey, load func() (SearchOutput, error)) (SearchOutput, error) {
	out, err := load()
	if err == nil && ctx.Err() != nil {
		return SearchOutput{}, ctx.Err()
	}
	if err == nil && len(out.Results) > 0 {
		ttl := 5 * time.Minute
		if len(out.Warnings) > 0 {
			ttl = 30 * time.Second
		}
		a.cacheMu.Lock()
		if key.epoch == a.cacheEpoch {
			if len(a.cache) >= 200 {
				a.cache = map[string]cacheEntry{}
			}
			a.cache[key.identity] = cacheEntry{out, time.Now().Add(ttl)}
		}
		a.cacheMu.Unlock()
	}
	return out, err
}
