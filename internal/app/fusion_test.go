package app

import (
	"math"
	"testing"
)

func TestFusionIndependentRankPermutationsTie(t *testing.T) {
	// Every URL has the same three independent ranks. Adding the votes in
	// provider or map order can produce a one-ULP difference before sorting.
	a := Hit{URL: "https://example.org/a"}
	b := Hit{URL: "https://example.org/b"}
	c := Hit{URL: "https://example.org/c"}
	rows := map[string][]Hit{
		"brave":  {a, b, {}, {}, {}, c},
		"exa":    {c, a, {}, {}, {}, b},
		"tavily": {b, c, {}, {}, {}, a},
	}
	for i := 0; i < 32; i++ {
		got := fuse(rows, SearchInput{MaxResults: 3})
		if len(got) != 3 {
			t.Fatalf("got %d hits, want 3", len(got))
		}
		for j, want := range []Hit{a, b, c} {
			if got[j].Score != got[0].Score || got[j].URL != want.URL {
				t.Fatalf("equal rank sets must tie and sort by URL, got %+v", got)
			}
		}
	}
}

func TestFusionCorrelatedVoteWeight(t *testing.T) {
	// Blank slots preserve the original rank. Repeated entries from one
	// provider must not add votes or overwrite the first rank.
	ranked := func(rank int) []Hit {
		hits := make([]Hit, rank+1)
		hits[rank-1].URL = "https://example.org/page"
		hits[rank].URL = "https://example.org/page?utm_source=copy"
		return hits
	}
	for i := 1; i <= 8; i++ {
		for j := 1; j <= 8; j++ {
			best, other := 60.0/float64(60+min(i, j)), 60.0/float64(60+max(i, j))
			for _, tc := range []struct {
				source string
				weight float64
			}{{"duckduckgo", 0.25}, {"exa", 1}} {
				rows := map[string][]Hit{"bing": ranked(i), tc.source: ranked(j)}
				got := fuse(rows, SearchInput{MaxResults: 8})
				if len(got) != 1 || len(got[0].Providers) != 2 ||
					got[0].Ranks["bing"] != i || got[0].Ranks[tc.source] != j {
					t.Fatalf("incorrect provenance for ranks %d, %d: %+v", i, j, got)
				}
				want := best + math.Log1p(tc.weight*other)
				if !(math.Abs(got[0].Score-want) < 1e-14) {
					t.Fatalf("bing %d, %s %d: score %.17g, want %.17g", i, tc.source, j, got[0].Score, want)
				}
			}
		}
	}
}

func TestFusionHostnameCapAndResultLimit(t *testing.T) {
	const host = "https://docs.example.org/"
	rows := map[string][]Hit{"exa": {
		{URL: host + "a"}, {URL: host + "b"}, {URL: host + "c"}, {URL: host + "d"},
		{URL: "https://other.example.org/e"},
	}}
	for _, tc := range []struct {
		domains []string
		last    string
	}{{nil, "https://other.example.org/e"}, {[]string{"docs.example.org"}, host + "d"}} {
		full := fuse(rows, SearchInput{MaxResults: 8, IncludeDomains: tc.domains})
		if len(full) != 4 || full[3].URL != tc.last {
			t.Fatalf("unexpected domain selection: %+v", full)
		}
		for n := 1; n <= len(full); n++ {
			top := fuse(rows, SearchInput{MaxResults: n, IncludeDomains: tc.domains})
			if len(top) != n {
				t.Fatalf("limit %d returned %d hits", n, len(top))
			}
			for k := range top {
				if top[k].URL != full[k].URL {
					t.Fatalf("limit %d changed rank %d", n, k+1)
				}
			}
		}
	}
}
