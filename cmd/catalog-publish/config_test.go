package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pipes"), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "catalog-publish.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const twoPipelines = `
discovery:
  publishUrl: ${TEST_PUBLISH_URL}
  networkId: ${TEST_NETWORK:-oan.dev}
output:
  mode: api
defaults:
  participantId: mandi
  dir: pipes
  file: pipeline.yaml
  inputs:
    mode: daily
pipelines:
  - name: mandi
    capability: MandiPrice
    inputs:
      fromDate: "2026-12-01"
  - name: weather
    capability: Weather
    participantId: imd
`

func TestLoadExpandsVariablesAndAppliesDefaults(t *testing.T) {
	t.Setenv("TEST_PUBLISH_URL", "http://discovery:8080")
	path := writeConfig(t, twoPipelines)

	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Discovery.PublishURL != "http://discovery:8080" || cfg.Discovery.NetworkID != "oan.dev" {
		t.Errorf("discovery = %+v", cfg.Discovery)
	}
	mandi, err := cfg.Pipeline("mandi")
	if err != nil {
		t.Fatal(err)
	}
	if mandi.ParticipantID != "mandi" || mandi.File != "pipeline.yaml" {
		t.Errorf("defaults not applied: %+v", mandi)
	}
	if mandi.Inputs["mode"] != "daily" || mandi.Inputs["fromDate"] != "2026-12-01" {
		t.Errorf("inputs = %v, want defaults merged with the pipeline's own", mandi.Inputs)
	}
	weather, _ := cfg.Pipeline("weather")
	if weather.ParticipantID != "imd" {
		t.Errorf("weather participantId = %q, want its own value kept", weather.ParticipantID)
	}
	if got := cfg.PipelineDir(mandi); got != filepath.Join(filepath.Dir(path), "pipes") {
		t.Errorf("PipelineDir = %q, want it next to the config", got)
	}
	if err := cfg.Validate(mandi); err != nil {
		t.Errorf("Validate: %v", err)
	}
}

func TestLoadRefusesBadConfigs(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{"unset variable", "discovery:\n  publishUrl: ${TEST_UNSET_VARIABLE}\npipelines:\n  - name: a\n", "TEST_UNSET_VARIABLE"},
		{"unknown key", "pipelines:\n  - name: a\n    colour: blue\n", "colour"},
		{"no pipelines", "output:\n  mode: files\n", "declares no pipelines"},
		{"not yaml", "pipelines: [", "parsing config"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Load(writeConfig(t, tt.body))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestLoadReportsAMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Error("want an error for a missing file")
	}
}

func TestPipelineSelection(t *testing.T) {
	cfg := &Config{Pipelines: []PipelineConfig{{Name: "b"}, {Name: "a"}}}

	if _, err := cfg.Pipeline(""); err == nil || !strings.Contains(err.Error(), "a, b") {
		t.Errorf("no name with two pipelines: err = %v", err)
	}
	if _, err := cfg.Pipeline("c"); err == nil || !strings.Contains(err.Error(), `"c"`) {
		t.Errorf("unknown name: err = %v", err)
	}
	single := &Config{Pipelines: []PipelineConfig{{Name: "only"}}}
	if p, err := single.Pipeline(""); err != nil || p.Name != "only" {
		t.Errorf("single pipeline = %+v, %v", p, err)
	}
}

func TestOutputModes(t *testing.T) {
	tests := []struct {
		mode      string
		files     bool
		api       bool
		describes string
	}{
		{"", true, false, "files"},
		{"files", true, false, "files"},
		{" API ", false, true, "api"},
		{"both", true, true, "both"},
	}
	for _, tt := range tests {
		o := OutputConfig{Mode: tt.mode}
		if o.WritesFiles() != tt.files || o.PublishesToAPI() != tt.api {
			t.Errorf("mode %q: files=%v api=%v", tt.mode, o.WritesFiles(), o.PublishesToAPI())
		}
		if !strings.HasPrefix(o.Describe(), tt.describes) {
			t.Errorf("mode %q describes as %q", tt.mode, o.Describe())
		}
	}
}

func validPipeline() PipelineConfig {
	return PipelineConfig{Name: "mandi", Capability: "MandiPrice", ParticipantID: "mandi", Dir: ".", File: "p.yaml"}
}

func TestValidateRefusesIncompleteConfigs(t *testing.T) {
	tests := []struct {
		name   string
		cfg    Config
		change func(*PipelineConfig)
		want   string
	}{
		{"unknown mode", Config{Output: OutputConfig{Mode: "email"}}, nil, "output.mode"},
		{"files without dir", Config{Output: OutputConfig{Mode: "files"}}, nil, "output.dir is empty"},
		{"api without discovery", Config{Output: OutputConfig{Mode: "api"}}, nil, "discovery.networkId, discovery.publishUrl"},
		{"missing identity", Config{Output: OutputConfig{Mode: "files", Dir: "out"}},
			func(p *PipelineConfig) { p.ParticipantID = " " }, "participantId"},
		{"missing dir on disk", Config{Output: OutputConfig{Mode: "files", Dir: "out"}},
			func(p *PipelineConfig) { p.Dir = "/does/not/exist" }, "pipeline dir"},
		{"bad timeout", Config{Output: OutputConfig{Mode: "files", Dir: "out"}},
			func(p *PipelineConfig) { p.Timeout = "soon" }, "not a duration"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := validPipeline()
			if tt.change != nil {
				tt.change(&p)
			}
			err := tt.cfg.Validate(p)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want it to mention %q", err, tt.want)
			}
		})
	}
}

func TestValidateRefusesABadDiscoveryTimeout(t *testing.T) {
	cfg := Config{Output: OutputConfig{Mode: "files", Dir: "out"}}
	cfg.Discovery.Timeout = "-1m"
	if err := cfg.Validate(validPipeline()); err == nil || !strings.Contains(err.Error(), "not positive") {
		t.Errorf("err = %v", err)
	}
}

func TestOutDirPrefersThePipelinesOwn(t *testing.T) {
	cfg := Config{Output: OutputConfig{Mode: "both", Dir: "shared"}}
	if got := cfg.OutDir(PipelineConfig{OutDir: "own"}); got != "own" {
		t.Errorf("OutDir = %q, want own", got)
	}
	if got := cfg.OutDir(PipelineConfig{}); got != "shared" {
		t.Errorf("OutDir = %q, want shared", got)
	}
	if got := (&Config{Output: OutputConfig{Mode: "api"}}).OutDir(PipelineConfig{OutDir: "own"}); got != "" {
		t.Errorf("api mode OutDir = %q, want none", got)
	}
}

func TestTimeoutsDefaultWhenEmpty(t *testing.T) {
	cfg := &Config{}
	if d, err := cfg.Timeout(PipelineConfig{}); err != nil || d != 2*time.Hour {
		t.Errorf("run timeout = %v, %v", d, err)
	}
	if d, err := cfg.DiscoveryTimeout(); err != nil || d != 2*time.Minute {
		t.Errorf("discovery timeout = %v, %v", d, err)
	}
	if d, err := cfg.Timeout(PipelineConfig{Timeout: "90m"}); err != nil || d != 90*time.Minute {
		t.Errorf("stated timeout = %v, %v", d, err)
	}
}

func TestOverridesKeepIdentityFromConfig(t *testing.T) {
	cfg := &Config{}
	cfg.Discovery.NetworkID = "oan.dev"
	p := PipelineConfig{Name: "mandi", ParticipantID: "mandi",
		Inputs: map[string]string{"mode": "daily", "participantId": "someone-else"}}

	got := cfg.Overrides(p)

	want := map[string]string{
		"publish.mandi.schedule":      "* * * * *",
		"publish.mandi.mode":          "daily",
		"publish.mandi.participantId": "mandi",
		"publish.mandi.networkId":     "oan.dev",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %q, want %q", key, got[key], value)
		}
	}
	if s := cfg.Overrides(PipelineConfig{Name: "x", Schedule: "0 6 * * *"})["publish.x.schedule"]; s != "0 6 * * *" {
		t.Errorf("stated schedule = %q", s)
	}
}

func TestExpand(t *testing.T) {
	t.Setenv("TEST_EXPAND_SET", "value")
	tests := []struct {
		in      string
		want    string
		missing bool
	}{
		{"plain", "plain", false},
		{"a-${TEST_EXPAND_SET}-b", "a-value-b", false},
		{"${TEST_EXPAND_UNSET:-fallback}", "fallback", false},
		{"${TEST_EXPAND_UNSET}", "", true},
		{"cost $5 and ${unterminated", "cost $5 and ${unterminated", false},
	}
	for _, tt := range tests {
		var missing []string
		if got := expand(tt.in, &missing); got != tt.want || (len(missing) > 0) != tt.missing {
			t.Errorf("expand(%q) = %q missing=%v", tt.in, got, missing)
		}
	}
}

func TestDedupeKeepsFirstOccurrence(t *testing.T) {
	if got := strings.Join(dedupe([]string{"a", "b", "a"}), ","); got != "a,b" {
		t.Errorf("dedupe = %q", got)
	}
}
