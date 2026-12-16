package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/beckn-one/beckn-onix/pkg/plugin/implementation/catalogpublisher/pipeline"
)

func publishTo(t *testing.T, status int, body string) pipeline.Outcome {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/publish" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("request = %s %s", r.URL.Path, r.Header.Get("Content-Type"))
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)

	sink := &discoverySink{client: &http.Client{Timeout: 5 * time.Second}}
	return sink.Publish(context.Background(), server.URL, []byte(`{}`))
}

func TestDiscoverySinkVerdicts(t *testing.T) {
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"accepted", 200, `{"message":{"results":[{"catalogId":"c1","status":"ACCEPTED"}]}}`, pipeline.StatusPublished},
		{"partial", 200, `{"message":{"results":[{"catalogId":"c1","status":"PARTIAL"}]}}`, pipeline.StatusRejected},
		{"no results", 200, `{"message":{"results":[]}}`, pipeline.StatusRejected},
		{"unreadable", 200, `not json`, pipeline.StatusTransportError},
		{"http error", 500, `boom`, pipeline.StatusRejected},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := publishTo(t, tt.status, tt.body); got.Status != tt.want {
				t.Errorf("status = %q (%s), want %q", got.Status, got.Reason, tt.want)
			}
		})
	}
}

func TestDiscoverySinkReportsAnUnreachableIndex(t *testing.T) {
	sink := &discoverySink{client: &http.Client{Timeout: time.Second}}
	got := sink.Publish(context.Background(), "http://127.0.0.1:1", []byte(`{}`))
	if got.Status != pipeline.StatusTransportError {
		t.Errorf("status = %q, want a transport error", got.Status)
	}
}

func TestDiscoverySinkDoesNotRetire(t *testing.T) {
	got := (&discoverySink{}).Retire(context.Background(), "http://x", pipeline.Retirement{})
	if got.Status != pipeline.StatusRejected {
		t.Errorf("status = %q", got.Status)
	}
}

const builtCatalog = `{"message":{
  "catalogs":[{"descriptor":{"name":"Karnataka"},"resources":[
    {"id":"r1","geo":{"type":"Point","coordinates":[77.5,12.9]}},
    {"id":"r2","area":{"inner":[{"type":"Polygon","coordinates":[]}]}}]}],
  "publishDirectives":[{"updateMode":"replace"}]}}`

func TestReadCatalogCountsWhatTheDocumentCarries(t *testing.T) {
	got := readCatalog(pipeline.BuiltCatalog{Slug: "ka", CatalogID: "cat-ka", Content: []byte(builtCatalog)})

	if got.name != "Karnataka" || got.resources != 2 || got.geometries != 2 || got.updateMode != "replace" {
		t.Errorf("facts = %+v", got)
	}
}

func TestReadCatalogNamesAnUnreadableDocument(t *testing.T) {
	got := readCatalog(pipeline.BuiltCatalog{Content: []byte("{")})
	if !strings.HasPrefix(got.name, "UNREADABLE") {
		t.Errorf("name = %q", got.name)
	}
	if empty := readCatalog(pipeline.BuiltCatalog{Content: []byte(`{"message":{}}`)}); empty.resources != 0 {
		t.Errorf("empty document = %+v", empty)
	}
}

func TestUpdateModesNamesEveryModeSeen(t *testing.T) {
	if got := updateModes(nil); got != "none" {
		t.Errorf("no catalogs = %q", got)
	}
	facts := []catalogFacts{{updateMode: "replace"}, {updateMode: "merge"}, {updateMode: "replace"}}
	if got := updateModes(facts); got != "merge+replace" {
		t.Errorf("mixed = %q", got)
	}
}

func TestSmallHelpers(t *testing.T) {
	if got := truncate([]byte(strings.Repeat("a", 301))); len([]rune(got)) != 301 || !strings.HasSuffix(got, "…") {
		t.Errorf("truncate kept %d runes", len([]rune(got)))
	}
	if got := truncateStr("Maharashtra", 5); got != "Maha…" {
		t.Errorf("truncateStr = %q", got)
	}
	if got := strings.Join(sortedKeys(map[string]int{"b": 1, "a": 2, "c": 3}), ","); got != "a,b,c" {
		t.Errorf("sortedKeys = %q", got)
	}
	if got := orNone(""); !strings.HasPrefix(got, "(none") {
		t.Errorf("orNone = %q", got)
	}
	t.Setenv("TEST_ENV_OR", "set")
	if envOr("TEST_ENV_OR", "fallback") != "set" || envOr("TEST_ENV_OR_UNSET", "fallback") != "fallback" {
		t.Error("envOr did not prefer the environment")
	}
}

func TestPrintReportSaysWhatLanded(t *testing.T) {
	report := pipeline.RunReport{
		Catalogs: []pipeline.BuiltCatalog{{Slug: "ka", CatalogID: "cat-ka", Content: []byte(builtCatalog)}},
		Counters: map[string]int{"groups": 1},
		Published: &pipeline.Result{Outcomes: []pipeline.Outcome{
			{CatalogID: "cat-ka", Status: pipeline.StatusPublished}}},
	}
	cfg := &Config{Output: OutputConfig{Mode: "api"}}

	out := captureStdout(t, func() {
		printReport(report, validPipeline(), cfg, map[string]string{"publish.mandi.mode": "daily"}, true)
	})

	for _, want := range []string{"cat-ka", "Karnataka", "published OK:         1 / 1", "mode=daily"} {
		if !strings.Contains(out, want) {
			t.Errorf("report is missing %q:\n%s", want, out)
		}
	}
}

func TestRunShowConfigPublishesNothing(t *testing.T) {
	path := writeConfig(t, "output:\n  mode: files\n  dir: out\npipelines:\n  - name: mandi\n    capability: MandiPrice\n    participantId: mandi\n    dir: pipes\n    file: p.yaml\n")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	out := captureStdout(t, func() {
		if err := run(path, "", true, log); err != nil {
			t.Fatal(err)
		}
	})

	if !strings.Contains(out, "(not used; this mode publishes nothing)") || !strings.Contains(out, "publish.mandi.participantId") {
		t.Errorf("show-config output:\n%s", out)
	}
}

func TestRunStopsOnAnInvalidConfig(t *testing.T) {
	path := writeConfig(t, "output:\n  mode: email\npipelines:\n  - name: mandi\n")
	if err := run(path, "", false, slog.New(slog.NewTextHandler(io.Discard, nil))); err == nil {
		t.Error("want an error for an unknown output mode")
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	original := os.Stdout
	os.Stdout = write
	defer func() { os.Stdout = original }()

	fn()
	_ = write.Close()
	out, _ := io.ReadAll(read)
	return string(out)
}
