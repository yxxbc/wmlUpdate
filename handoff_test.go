package wmlupdate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/lock"
	"github.com/yxxbc/wmlUpdate/internal/platform"
	"github.com/yxxbc/wmlUpdate/internal/state"
)

func TestExportHandoff(t *testing.T) {
	for _, tc := range []struct{ name, stored, code string }{
		{"fresh", "", ""}, {"same", "1.2.3-rc.1+abc", ""}, {"different build", "1.2.3-rc.1+def", "state"},
		{"corrupt version", "not-semver", "state"}, {"journal", "", "state"}, {"plan", "", "state"}, {"completed", "", ""},
		{"foreign", "", "state"}, {"cancelled", "", "cancelled"}, {"busy", "", "locked"}, {"invalid", "", "config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			cfg := &Config{AppID: "com.example.bridge", StateDir: dir, Channel: "Preview", Install: InstallConfig{Type: "external"},
				Source: SourceConfig{Type: SourceStatic, ManifestURL: "https://example.org/private?token=secret", Headers: map[string]string{"Authorization": "secret"}}}
			u, err := New(Options{Config: cfg, BaseDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			defer u.Close()
			store := state.Store{Dir: dir}
			st := &state.State{AppID: cfg.AppID, InstalledVersion: tc.stored, Backups: []state.Backup{{Path: "private"}}}
			ctx := t.Context()
			current := "v1.2.3-rc.1+abc"
			switch tc.name {
			case "foreign":
				st.AppID = "another.app"
			case "journal":
				st.Pending = &state.Pending{Phase: "backed_up"}
			case "plan", "completed":
				plans := filepath.Join(dir, "plans")
				if err := os.MkdirAll(plans, 0700); err != nil {
					t.Fatal(err)
				}
				file := "task.json"
				if tc.name == "completed" {
					file += ".result"
				}
				if err := os.WriteFile(filepath.Join(plans, file), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			case "busy":
				lk, err := lock.Acquire(ctx, dir, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				defer lk.Release()
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "invalid":
				current = ""
			}
			if tc.name != "fresh" {
				if err := store.Save(st); err != nil {
					t.Fatal(err)
				}
			}
			before, readErr := os.ReadFile(store.Path())
			h, err := u.ExportHandoff(ctx, current)
			after, afterErr := os.ReadFile(store.Path())
			if tc.name == "fresh" {
				if !os.IsNotExist(readErr) || !os.IsNotExist(afterErr) {
					t.Fatal("unexpected persisted state")
				}
			} else if readErr != nil || afterErr != nil || string(before) != string(after) {
				t.Fatal("state changed")
			}
			if Code(err) != tc.code {
				t.Fatalf("want %q, got %v", tc.code, err)
			}
			if err != nil {
				if h != nil {
					t.Fatal("partial export")
				}
				if tc.name == "cancelled" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				return
			}
			data, err := json.Marshal(h)
			if err != nil {
				t.Fatal(err)
			}
			var got map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			p := platform.Current()
			want := map[string]any{"schema_version": float64(1), "app_id": cfg.AppID, "installed_version": "1.2.3-rc.1+abc", "channel": "preview", "os": p.OS, "arch": p.Arch}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("unexpected export: %s", data)
			}
		})
	}
}
