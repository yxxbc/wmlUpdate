package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestShowcaseCatalogAndResults(t *testing.T) {
	root, err := findModuleRoot()
	if err != nil {
		t.Skip(err)
	}
	cat, err := loadCatalog(filepath.Join(root, "showcase", "catalog.json"), root)
	if err != nil {
		t.Fatal(err)
	}
	if cat.SchemaVersion != 1 || len(cat.Scenarios) == 0 {
		t.Fatalf("unexpected catalog: %+v", cat)
	}
	for _, spec := range cat.Scenarios {
		if _, ok := showcaseRunners[spec.ID]; !ok {
			t.Fatalf("scenario %q has no runner", spec.ID)
		}
	}
	resultsPath := filepath.Join(root, "showcase", "results.json")
	if _, err := os.Stat(resultsPath); err != nil {
		t.Skip("showcase/results.json not recorded yet")
	}
	data, err := os.ReadFile(resultsPath)
	if err != nil {
		t.Fatal(err)
	}
	var res resultsFile
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	if res.SchemaVersion != 1 {
		t.Fatalf("results schema_version=%d", res.SchemaVersion)
	}
	known := map[string]bool{}
	for _, spec := range cat.Scenarios {
		known[spec.ID] = true
	}
	for _, ev := range res.Scenarios {
		if !known[ev.ID] {
			t.Fatalf("results contain unknown scenario %q", ev.ID)
		}
		switch ev.Status {
		case "verified", "failed", "skipped":
		default:
			t.Fatalf("scenario %q has invalid status %q", ev.ID, ev.Status)
		}
		if ev.Status == "verified" && len(ev.Verified) == 0 {
			t.Fatalf("verified scenario %q has no verified claims", ev.ID)
		}
	}
}
