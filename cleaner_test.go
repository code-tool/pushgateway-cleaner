package main

import (
	"bytes"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func noEnv(string) string { return "" }

func groupJSON(labels string, pushed time.Time) string {
	return fmt.Sprintf(`{"labels":%s,"push_time_seconds":{"metrics":[{"value":"%e"}]}}`, labels, float64(pushed.Unix()))
}

func fakeGateway(t *testing.T, deleteStatus func(path string) int, groups ...string) (*httptest.Server, *[]string) {
	t.Helper()
	deleted := &[]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			*deleted = append(*deleted, r.URL.Path)
			w.WriteHeader(deleteStatus(r.URL.Path))
			return
		}
		if r.URL.Path != "/prefix/api/v1/metrics" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"status":"success","data":[%s]}`, strings.Join(groups, ","))
	}))
	t.Cleanup(srv.Close)
	return srv, deleted
}

func accepted(string) int { return http.StatusAccepted }

func TestDeletesOnlyExpired(t *testing.T) {
	now := time.Now()
	srv, deleted := fakeGateway(t, accepted,
		groupJSON(`{"job":"old","path":"/a\"b"}`, now.Add(-2*time.Hour)),
		groupJSON(`{"job":"fresh"}`, now.Add(-30*time.Minute)))

	var out bytes.Buffer
	if code := run([]string{"--metric-url=" + srv.URL + "/prefix/metrics"}, noEnv, &out, &out); code != 0 {
		t.Fatalf("exit code %d: %s", code, &out)
	}
	want := []string{"/prefix/metrics/job@base64/b2xk/path@base64/L2EiYg"}
	if !slices.Equal(*deleted, want) {
		t.Errorf("deleted %v, want %v", *deleted, want)
	}

	*deleted = nil
	run([]string{"--metric-url=" + srv.URL + "/prefix/metrics", "--expiration-in-minutes=180"}, noEnv, &out, &out)
	if len(*deleted) != 0 {
		t.Errorf("custom expiration ignored, deleted %v", *deleted)
	}
}

func TestDryRun(t *testing.T) {
	srv, deleted := fakeGateway(t, accepted, groupJSON(`{"job":"old"}`, time.Unix(0, 0)))
	var out bytes.Buffer
	if code := run([]string{"--metric-url=" + srv.URL + "/prefix/metrics", "--dry-run"}, noEnv, &out, &out); code != 0 {
		t.Fatalf("exit code %d: %s", code, &out)
	}
	if len(*deleted) != 0 || !strings.Contains(out.String(), "would delete") {
		t.Errorf("deleted %v, output %s", *deleted, &out)
	}
}

func TestContinuesAfterFailures(t *testing.T) {
	old := time.Unix(1, 0)
	srv, deleted := fakeGateway(t, func(path string) int {
		if strings.HasSuffix(path, "/"+encodeValue("bad")) {
			return http.StatusInternalServerError
		}
		return http.StatusAccepted
	},
		`{"labels":{"job":"unreadable"},"push_time_seconds":{"metrics":[{"value":"NaN"}]}}`,
		groupJSON(`{"job":"bad"}`, old), groupJSON(`{"job":"good"}`, old))

	var out bytes.Buffer
	if code := run([]string{"--metric-url=" + srv.URL + "/prefix/metrics"}, noEnv, &out, &out); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
	if len(*deleted) != 2 {
		t.Errorf("delete attempts %v, want bad and good only", *deleted)
	}
}

func TestListFailure(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if code := run([]string{"--metric-url=" + srv.URL + "/metrics"}, noEnv, io.Discard, io.Discard); code != 1 {
		t.Errorf("exit code %d, want 1", code)
	}
}

func TestBasicAuthFromEnvIsSentButNotLogged(t *testing.T) {
	var user, pass string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, _ = r.BasicAuth()
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer srv.Close()
	env := func(k string) string { return map[string]string{basicAuthEnv: "me:s3cr:et"}[k] }
	var out bytes.Buffer
	run([]string{"--metric-url=" + srv.URL + "/metrics"}, env, &out, &out)
	if user != "me" || pass != "s3cr:et" {
		t.Errorf("got credentials %q %q", user, pass)
	}
	if strings.Contains(out.String(), "s3cr") {
		t.Errorf("password leaked: %s", &out)
	}
}

func TestInvalidArguments(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"--metric-url=pushgateway:9091/metrics"},
		{"--metric-url=http://pushgateway:9091"},
		{"--metric-url=http://p/metrics", "--expiration-in-minutes=0"},
		{"--metric-url=http://p/metrics", "--basic-auth=nocolon"},
		{"--metric-url=http://p/metrics", "extra"},
		{"--unknown"},
	} {
		if code := run(args, noEnv, io.Discard, io.Discard); code != 2 {
			t.Errorf("%q: exit code %d, want 2", args, code)
		}
	}
}

// TestRealPushgateway runs against an empty Pushgateway at PUSHGATEWAY_URL.
func TestRealPushgateway(t *testing.T) {
	base := os.Getenv("PUSHGATEWAY_URL")
	if base == "" {
		t.Skip("PUSHGATEWAY_URL is not set")
	}
	groups := []map[string]string{
		{"job": "plain"},
		{"job": "with/slash", "instance": "host:1"},
		{"job": "quoted", "path": `a"b\c,d=е`},
		{"job": "empty", "instance": "", "zone": ""},
	}
	for _, g := range groups {
		resp, err := http.Post(base+groupPath(g), "text/plain", strings.NewReader("m 1\n"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("push %v: %s", g, resp.Status)
		}
	}

	u, err := parseBaseURL(base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		found, err := testCleaner(u, 0).fetchGroups(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return len(found)
	}
	if err := testCleaner(u, 0).clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != len(groups) {
		t.Fatalf("%d groups after cleaning fresh ones, want %d", n, len(groups))
	}
	if err := testCleaner(u, 2*time.Hour).clean(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Errorf("%d groups left after expiry", n)
	}
}

func testCleaner(u *url.URL, skew time.Duration) *cleaner {
	return &cleaner{
		baseURL:    u,
		expiration: time.Hour,
		client:     http.DefaultClient,
		now:        func() time.Time { return time.Now().Add(skew) },
		log:        slog.New(slog.DiscardHandler),
	}
}
