//go:build provider_smoke

package app

import (
	"flag"
	"net/http"
	"os"
	"testing"
)

// A normal go test cannot include the live entry point, even when the
// scheduled workflow's repository variable is present in the environment.
var liveSmoke = flag.Bool("uas.live", false, "contact selected keyless search providers")

func TestProviderSmokeJob(t *testing.T) {
	a := smokeApp(t)
	mode := "offline fixtures"
	var next http.RoundTripper = roundTripFunc(smokeFixture)
	if *liveSmoke {
		mode = "live"
		next = a.client.upstream.Transport
	}
	report, ok := providerSmokeReport(a, os.Getenv("UAS_SMOKE_PROVIDERS"), next)
	report = "### Provider smoke (" + mode + ")\n\n" + report
	t.Log("\n" + report)
	if path := os.Getenv("UAS_SMOKE_REPORT"); path != "" {
		if err := os.WriteFile(path, []byte(report), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !ok {
		t.Fail()
	}
}
