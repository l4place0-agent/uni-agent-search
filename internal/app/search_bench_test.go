package app

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func BenchmarkFusion(b *testing.B) {
	providers := []string{"bing", "duckduckgo", "brave", "exa", "tavily", "zhihu", "doubao", "searxng"}
	for _, size := range []struct{ sources, hits int }{{2, 10}, {8, 20}} {
		b.Run(fmt.Sprintf("%dx%d", size.sources, size.hits), func(b *testing.B) {
			rows := make(map[string][]Hit)
			for _, p := range providers[:size.sources] {
				for i := 0; i < size.hits; i++ {
					// Half of the URLs overlap after tracking parameters are removed.
					path := p
					if i%2 == 0 {
						path = "shared"
					}
					rows[p] = append(rows[p], Hit{
						Title: "Search result", Snippet: "本地搜索样本",
						URL: fmt.Sprintf("https://docs%d.example.org/%s/%d?utm_source=%s", i%10, path, i, p),
					})
				}
			}
			in := SearchInput{MaxResults: size.hits}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if got := len(fuse(rows, in)); got != size.hits {
					b.Fatalf("got %d hits, want %d", got, size.hits)
				}
			}
		})
	}
}

// Measure the handler including authentication, serialization and SQLite
// logging. Only the mock upstream uses a loopback TCP connection.
func BenchmarkSearch(b *testing.B) {
	for _, tc := range []struct {
		name              string
		refresh, parallel bool
	}{{"Hit", false, false}, {"HitParallel", false, true}, {"Refresh", true, false}} {
		b.Run(tc.name, func(b *testing.B) {
			a, err := New(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { a.Close() })
			a.logger = slog.New(slog.NewTextHandler(io.Discard, nil))
			var upstream, failed atomic.Int64
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				upstream.Add(1)
				io.WriteString(w, `{"results":[{"title":"Go","url":"https://go.dev/doc/","content":"Official documentation"}]}`)
			}))
			b.Cleanup(mock.Close)
			if _, err := a.db.Exec("UPDATE providers SET enabled=(id='tavily'),base_url=?", mock.URL); err != nil {
				b.Fatal(err)
			}
			if _, err := a.addKey("tavily", "benchmark", "fixture-key", 1, 1); err != nil {
				b.Fatal(err)
			}
			handler := a.Handler()
			body := fmt.Sprintf(`{"query":"benchmark","providers":["tavily"],"no_cache":%t}`, tc.refresh)
			request := func() {
				r := httptest.NewRequest("POST", "/v1/search", strings.NewReader(body))
				r.Header.Set("Authorization", "Bearer "+a.clientToken)
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, r)
				if w.Code != 200 {
					failed.Add(1)
				}
			}
			request()
			if upstream.Swap(0) != 1 || failed.Load() != 0 {
				b.Fatal("warm-up failed")
			}
			b.ReportAllocs()
			b.ResetTimer()
			if tc.parallel {
				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						request()
					}
				})
			} else {
				for i := 0; i < b.N; i++ {
					request()
				}
			}
			b.StopTimer()
			var want int64
			if tc.refresh {
				want = int64(b.N)
			}
			if failed.Load() != 0 || upstream.Load() != want {
				b.Fatalf("failed=%d, upstream=%d, want %d calls", failed.Load(), upstream.Load(), want)
			}
		})
	}
}
