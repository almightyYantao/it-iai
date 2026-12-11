package api

import (
	"sort"
	"strings"
	"testing"
	"time"
)

const sampleMetrics = `# HELP traefik_service_requests_total How many HTTP requests processed on a service
# TYPE traefik_service_requests_total counter
traefik_service_requests_total{code="200",method="GET",protocol="http",service="proj-foo-bar-x1y2-app-80@kubernetes"} 12
traefik_service_requests_total{code="404",method="GET",protocol="http",service="proj-foo-bar-x1y2-app-80@kubernetes"} 3
traefik_service_requests_total{code="0",method="GET",protocol="websocket",service="proj-foo-a1b2-app-80@kubernetes"} 5
traefik_service_requests_total{code="302",method="GET",protocol="http",service="oauth2-proxy-errors-redirect-errorpage-service@kubernetescrd"} 9.9e+06
traefik_service_request_duration_seconds_bucket{code="200",le="0.1",service="proj-foo-a1b2-app-80@kubernetes"} 4
`

func TestParseTraefikRequests(t *testing.T) {
	got := parseTraefikRequests(strings.NewReader(sampleMetrics))
	if got["proj-foo-bar-x1y2-app-80@kubernetes"] != 15 {
		t.Fatalf("summed codes: got %v", got["proj-foo-bar-x1y2-app-80@kubernetes"])
	}
	if got["proj-foo-a1b2-app-80@kubernetes"] != 5 {
		t.Fatalf("websocket counted once, histogram ignored: got %v", got["proj-foo-a1b2-app-80@kubernetes"])
	}
	if got["oauth2-proxy-errors-redirect-errorpage-service@kubernetescrd"] != 9.9e6 {
		t.Fatalf("scientific notation: got %v", got["oauth2-proxy-errors-redirect-errorpage-service@kubernetescrd"])
	}
}

func TestSlugForService(t *testing.T) {
	slugs := []string{"foo-a1b2", "foo-bar-x1y2", "foo"}
	sort.Slice(slugs, func(i, j int) bool { return len(slugs[i]) > len(slugs[j]) })
	cases := map[string]string{
		"proj-foo-bar-x1y2-app-80@kubernetes":              "foo-bar-x1y2",
		"proj-foo-a1b2-app-overrides-cm-80@kubernetescrd":  "foo-a1b2",
		"proj-foo-app-80@kubernetes":                       "foo",
		"proj-unknown-app-80@kubernetes":                   "",
		"kube-system-admin-ui-80@kubernetes":               "",
		"oauth2-proxy-errors-redirect-errorpage-service@x": "",
	}
	for svc, want := range cases {
		if got := slugForService(svc, slugs); got != want {
			t.Errorf("%s: got %q want %q", svc, got, want)
		}
	}
}

func TestTrafficTrackerActiveServices(t *testing.T) {
	tr := &trafficTracker{prev: map[string]map[string]float64{}}
	// First scrape of a node only sets the baseline.
	if got := tr.activeServices("n1", map[string]float64{"a": 5, "b": 2}); len(got) != 0 {
		t.Fatalf("baseline: got %v", got)
	}
	got := tr.activeServices("n1", map[string]float64{"a": 7, "b": 2, "c": 1})
	sort.Strings(got)
	if strings.Join(got, ",") != "a,c" {
		t.Fatalf("grew + new series: got %v", got)
	}
	// Traefik restarted: counters dropped; anything non-zero since counts.
	got = tr.activeServices("n1", map[string]float64{"a": 1})
	if strings.Join(got, ",") != "a" {
		t.Fatalf("reset: got %v", got)
	}
	// A different node has its own baseline.
	if got := tr.activeServices("n2", map[string]float64{"a": 100}); len(got) != 0 {
		t.Fatalf("other node baseline: got %v", got)
	}
}

func TestSleepAt(t *testing.T) {
	st := idleSettings{Days: 30, WarnDays: 3}
	now := time.Now()

	// Recently active: sleeps 30 days after the last activity.
	last := now.Add(-10 * 24 * time.Hour)
	if got := st.sleepAt(last, nil); !got.Equal(last.Add(30 * 24 * time.Hour)) {
		t.Fatalf("active: got %v", got)
	}

	// Long idle and never warned (policy just enabled): not before warn_days from now.
	last = now.Add(-90 * 24 * time.Hour)
	if got := st.sleepAt(last, nil); got.Before(now.Add(3*24*time.Hour - time.Minute)) {
		t.Fatalf("unwarned long-idle sleeps too early: %v", got)
	}

	// Warned a day ago for this idle stretch: two more days.
	warned := now.Add(-24 * time.Hour)
	if got := st.sleepAt(last, &warned); !got.Equal(warned.Add(3 * 24 * time.Hour)) {
		t.Fatalf("warned: got %v", got)
	}

	// A warning older than the last activity belongs to a previous stretch.
	old := last.Add(-time.Hour)
	if got := st.sleepAt(last, &old); got.Before(now.Add(3*24*time.Hour - time.Minute)) {
		t.Fatalf("stale warning reused: %v", got)
	}

	// Warnings off: exactly days after the last activity.
	st.WarnDays = 0
	if got := st.sleepAt(last, nil); !got.Equal(last.Add(30 * 24 * time.Hour)) {
		t.Fatalf("no warn: got %v", got)
	}
}
