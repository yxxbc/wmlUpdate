package config

import (
	"strings"
	"testing"
	"time"
)

func mirrorConfigJSON(source string) string {
	return `{
	  "app_id": "com.example.mirrors",
	  "source": ` + source + `,
	  "install": {"type": "external"}
	}`
}

func TestMirrorSourceConfig(t *testing.T) {
	path := writeConfig(t, t.TempDir(), mirrorConfigJSON(`{
	  "type": "mirrors",
	  "health": {"failure_threshold": 2, "cooldown": "5m"},
	  "sources": [
	    {"type": "github", "owner": "acme", "repo": "app"},
	    {"type": "static", "manifest_url": "https://mirror.example.com/manifest.json"}
	  ]
	}`))
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Source.Type != "mirrors" || len(cfg.Source.Sources) != 2 {
		t.Fatalf("source = %+v", cfg.Source)
	}
	if cfg.Source.Health.FailureThreshold != 2 || cfg.Source.Health.Cooldown.Value() != 5*time.Minute {
		t.Fatalf("health = %+v", cfg.Source.Health)
	}
	if cfg.Source.Sources[0].APIBase != "https://api.github.com" {
		t.Fatalf("child github defaults missing: %+v", cfg.Source.Sources[0])
	}

	// Zero health fields pick documented defaults.
	path = writeConfig(t, t.TempDir(), mirrorConfigJSON(`{
	  "type": "mirrors",
	  "sources": [{"type": "static", "manifest_url": "https://m.example/manifest.json"}]
	}`))
	cfg, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Source.Health.FailureThreshold != DefaultMirrorFailureThreshold ||
		cfg.Source.Health.Cooldown.Value() != DefaultMirrorCooldown {
		t.Fatalf("default health = %+v", cfg.Source.Health)
	}
}

func TestMirrorSourceValidation(t *testing.T) {
	tooMany := make([]string, MaxMirrorSources+1)
	for i := range tooMany {
		tooMany[i] = `{"type":"static","manifest_url":"https://m.example/` + string(rune('a'+i)) + `/manifest.json"}`
	}
	for _, tc := range []struct {
		name, source, want string
	}{
		{"no sources", `{"type":"mirrors","sources":[]}`, "at least one"},
		{"too many", `{"type":"mirrors","sources":[` + strings.Join(tooMany, ",") + `]}`, "at most 16"},
		{"child chain", `{"type":"mirrors","sources":[{"type":"chain","sources":[{"type":"static","manifest_url":"https://m.example/m.json"}]}]}`, "nested source chains"},
		{"child mirrors", `{"type":"mirrors","sources":[{"type":"mirrors","sources":[{"type":"static","manifest_url":"https://m.example/m.json"}]}]}`, "nested mirror pools"},
		{"health on static", `{"type":"static","manifest_url":"https://m.example/m.json","health":{"failure_threshold":2}}`, "only valid for mirrors"},
		{"root owner", `{"type":"mirrors","owner":"acme","sources":[{"type":"static","manifest_url":"https://m.example/m.json"}]}`, "inside sources"},
		{"bad threshold", `{"type":"mirrors","sources":[{"type":"static","manifest_url":"https://m.example/m.json"}],"health":{"failure_threshold":101}}`, "between 1 and 100"},
		{"negative threshold", `{"type":"mirrors","sources":[{"type":"static","manifest_url":"https://m.example/m.json"}],"health":{"failure_threshold":-1}}`, "cannot be negative"},
		{"bad cooldown", `{"type":"mirrors","sources":[{"type":"static","manifest_url":"https://m.example/m.json"}],"health":{"cooldown":"soon"}}`, "duration"},
		{"zero cooldown", `{"type":"mirrors","sources":[{"type":"static","manifest_url":"https://m.example/m.json"}],"health":{"cooldown":"0s"}}`, "positive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, t.TempDir(), mirrorConfigJSON(tc.source))
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}
