package config

import (
	"strings"
	"testing"
	"time"
)

func TestManagerAdaptersConfig(t *testing.T) {
	t.Setenv("ADAPTER_SECRET", "s3cret")
	dir := t.TempDir()
	path := writeConfig(t, dir, `{
	  "schema_version": 1,
	  "app_id": "com.example.adapter",
	  "source": {"type": "static", "manifest_url": "https://updates.example.test/manifest.json"},
	  "install": {"type": "external", "update_policy": "managed", "manager": "spark.aptss"},
	  "manager_adapters": [
	    {
	      "id": "org.example.spark-aptss",
	      "enabled": true,
	      "transport": "exec",
	      "command": "/usr/libexec/wml-adapters/spark-aptss",
	      "args": ["--quiet"],
	      "timeout": "5m",
	      "env": {"ADAPTER_SECRET": "${ADAPTER_SECRET}"}
	    },
	    {
	      "id": "org.example.other",
	      "command": "C:\\Program Files\\Adapter\\adapter.exe"
	    }
	  ]
	}`)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.ManagerAdapters) != 2 {
		t.Fatalf("adapters = %d", len(cfg.ManagerAdapters))
	}
	a := cfg.ManagerAdapters[0]
	if a.ID != "org.example.spark-aptss" || !a.Enabled || a.Transport != "exec" || a.Timeout.Value() != 5*time.Minute {
		t.Fatalf("adapter[0] = %+v", a)
	}
	if a.Env["ADAPTER_SECRET"] != "s3cret" {
		t.Fatalf("env not expanded: %+v", a.Env)
	}
	other := cfg.ManagerAdapters[1]
	if other.Enabled || other.Transport != "exec" || other.Timeout.Value() != 30*time.Minute {
		t.Fatalf("adapter[1] defaults = %+v", other)
	}
}

func TestManagerAdaptersValidation(t *testing.T) {
	base := func(adapters string) string {
		return `{
		  "app_id": "com.example.adapter",
		  "source": {"type": "static", "manifest_url": "https://updates.example.test/manifest.json"},
		  "install": {"type": "external"},
		  "manager_adapters": ` + adapters + `
		}`
	}
	for _, tc := range []struct {
		name, adapters, want string
	}{
		{"relative command", `[{"id":"org.example.a","command":"bin/adapter"}]`, "absolute path"},
		{"id without dot", `[{"id":"adapter","command":"/bin/adapter"}]`, "namespaced id"},
		{"duplicate id", `[{"id":"org.example.a","command":"/bin/a"},{"id":"org.example.a","command":"/bin/b"}]`, "duplicates"},
		{"bad transport", `[{"id":"org.example.a","transport":"grpc","command":"/bin/a"}]`, "transport"},
		{"missing command", `[{"id":"org.example.a"}]`, "command is required"},
		{"newline command", `[{"id":"org.example.a","command":"/bin/a\nx"}]`, "newlines"},
		{"too many args", `[{"id":"org.example.a","command":"/bin/a","args":[` + strings.Repeat(`"x",`, 65) + `"x"]}]`, "args"},
		{"unset env", `[{"id":"org.example.a","command":"/bin/a","env":{"X":"${DEFINITELY_UNSET_ADAPTER}"}}]`, "DEFINITELY_UNSET_ADAPTER"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := writeConfig(t, t.TempDir(), base(tc.adapters))
			_, err := Load(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
	// Disabled adapters still validate their command.
	path := writeConfig(t, t.TempDir(), base(`[{"id":"org.example.a","enabled":false,"command":"relative"}]`))
	if _, err := Load(path); err == nil {
		t.Fatal("disabled adapter with relative command accepted")
	}
}
