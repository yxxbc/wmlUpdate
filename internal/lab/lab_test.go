package lab

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEcosystemCatalogValid(t *testing.T) {
	root, err := findModuleRoot()
	if err != nil {
		t.Skip(err)
	}
	if err := ValidateEcosystemCatalog(root); err != nil {
		t.Fatal(err)
	}
}

func TestSanitizeLabEnv(t *testing.T) {
	t.Setenv("WML_LAB_SYNC", "prepared")
	t.Setenv("WML_LAB_SYNC_FILE", "ambient.marker")
	env := sanitizeLabEnv([]string{"WML_LAB_SYNC=explicit", "OTHER=1"})
	var syncs []string
	foundOther := false
	for _, entry := range env {
		switch {
		case strings.HasPrefix(entry, "WML_LAB_SYNC="):
			syncs = append(syncs, entry)
		case strings.HasPrefix(entry, "WML_LAB_SYNC_FILE="):
			t.Fatalf("ambient sync marker survived: %q", entry)
		case entry == "OTHER=1":
			foundOther = true
		}
	}
	if len(syncs) != 1 || syncs[0] != "WML_LAB_SYNC=explicit" {
		t.Fatalf("sync entries = %v, want only explicit", syncs)
	}
	if !foundOther {
		t.Fatal("unrelated environment was dropped")
	}
}

func TestFreshDirRemovesStaleContents(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "scenario")
	if err := FreshDir(dir); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, "stale.marker")
	if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := FreshDir(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale file survived FreshDir: %v", err)
	}
}

func TestResolveSuites(t *testing.T) {
	got, err := resolveSuites([]string{"interrupt,network", "interrupt"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "interrupt,network" {
		t.Fatalf("suites = %v", got)
	}
	all, err := resolveSuites([]string{"all"})
	if err != nil || len(all) != len(AllSuites) {
		t.Fatalf("all = %v, %v", all, err)
	}
	if _, err := resolveSuites([]string{"nope"}); err == nil {
		t.Fatal("unknown suite accepted")
	}
}

func TestParseCLI(t *testing.T) {
	stdout := strings.Join([]string{
		`{"type":"log","phase":"source","message":"querying"}`,
		`{"type":"result","data":{"status":"updated","current_version":"2.0.0"}}`,
	}, "\n")
	res := parseCLI(0, stdout, "", 5*time.Millisecond)
	if res.ExitCode != 0 || res.Result["status"] != "updated" || len(res.Events) != 1 {
		t.Fatalf("unexpected parse: %+v", res)
	}
	errOut := `{"type":"error","error":{"code":"integrity","message":"bad checksum"}}`
	failed := parseCLI(4, errOut, "", 0)
	if failed.Error == nil || failed.Error.Code != "integrity" {
		t.Fatalf("expected typed error: %+v", failed)
	}
	plain := parseCLI(0, `{"schema_version":1,"installed_version":"1.0.0"}`, "", 0)
	if plain.Result["installed_version"] != "1.0.0" {
		t.Fatalf("plain JSON result: %+v", plain)
	}
}

func TestPercentile(t *testing.T) {
	values := []time.Duration{5, 1, 4, 2, 3}
	if got := percentile(values, 0.5); got != 3 {
		t.Fatalf("p50 = %v", got)
	}
	if got := percentile(values, 1); got != 5 {
		t.Fatalf("max = %v", got)
	}
	if got := percentile(nil, 0.5); got != 0 {
		t.Fatalf("empty = %v", got)
	}
}

func TestSeedAndCheckInstalled(t *testing.T) {
	root := t.TempDir()
	dirTarget := filepath.Join(root, "dir")
	if err := SeedDirectory(dirTarget, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	if err := CheckInstalled(dirTarget, "directory", "1.2.3"); err != nil {
		t.Fatal(err)
	}
	if err := CheckInstalled(dirTarget, "directory", "9.9.9"); err == nil {
		t.Fatal("version mismatch accepted")
	}
	fileTarget := filepath.Join(root, "app.bin")
	if err := SeedFile(fileTarget, "1.2.3"); err != nil {
		t.Fatal(err)
	}
	if err := CheckInstalled(fileTarget, "file", "1.2.3"); err != nil {
		t.Fatal(err)
	}
	if _, present, err := InstalledVersion(filepath.Join(root, "missing"), "directory"); err != nil || present {
		t.Fatalf("missing target: present=%v err=%v", present, err)
	}
}

func TestChaosServerFaultsAndReset(t *testing.T) {
	dir := t.TempDir()
	body := strings.Repeat("abcdefghij", 8)
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	server := NewChaosServer(dir)
	defer server.Close()

	server.FailNext("/manifest.json", 1, 503)
	resp, err := http.Get(server.URL() + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("injected status = %d", resp.StatusCode)
	}
	resp, err = http.Get(server.URL() + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(data) != body {
		t.Fatalf("recovered request: %d %q", resp.StatusCode, data)
	}

	server.TruncateNext("/manifest.json", 1, 5)
	resp, err = http.Get(server.URL() + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("truncated response read without error")
	}
	resp.Body.Close()

	server.FailNext("/manifest.json", 3, 500)
	server.ResetChaos()
	resp, err = http.Get(server.URL() + "/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("ResetChaos did not clear faults: %d", resp.StatusCode)
	}

	reached, release := server.HoldNext("/manifest.json", 0)
	done := make(chan error, 1)
	go func() {
		resp, err := http.Get(server.URL() + "/manifest.json")
		if err == nil {
			resp.Body.Close()
		}
		done <- err
	}()
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("held request did not arrive")
	}
	release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("held request did not finish after release")
	}
}
