package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestHandoffCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "updater.json")
	if err := os.WriteFile(path, []byte(`{"app_id":"example","state_dir":"state","source":{"type":"github","owner":"test","repo":"test"},"install":{"type":"external"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{nil, false},
		{[]string{"--current-version", "1.0.0", "--channel", "beta"}, false},
		{[]string{"--current-version", "v1.0.0", "--json"}, true},
		{[]string{"--current-version", "v1.0.0"}, true},
	} {
		args := tc.args
		a := newApp()
		var buf bytes.Buffer
		a.root.SetOut(&buf)
		a.root.SetArgs(append([]string{"handoff", "--config", path}, args...))
		err := a.root.ExecuteContext(t.Context())
		if !tc.ok {
			if err == nil || buf.Len() != 0 {
				t.Fatalf("expected rejection for %v", args)
			}
			continue
		}
		var h map[string]any
		if err != nil || json.Unmarshal(buf.Bytes(), &h) != nil || h["installed_version"] != "1.0.0" || h["app_id"] != "example" {
			t.Fatalf("%s: %v", buf.String(), err)
		}
	}
}
