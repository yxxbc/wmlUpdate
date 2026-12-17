package lab

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type ecosystemCatalog struct {
	SchemaVersion int                  `json:"schema_version"`
	Name          string               `json:"name"`
	Updated       string               `json:"updated"`
	VersionLine   string               `json:"version_line,omitempty"`
	Surfaces      []ecosystemSurface   `json:"surfaces"`
	Adapters      []ecosystemAdapter   `json:"adapters"`
	Community     []ecosystemCommunity `json:"community"`
	Conformance   ecosystemConformance `json:"conformance"`
}

type ecosystemSurface struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Kind       string   `json:"kind"`
	Status     string   `json:"status"`
	Languages  []string `json:"languages"`
	Docs       string   `json:"docs"`
	Entrypoint string   `json:"entrypoint"`
	Examples   []string `json:"examples"`
}

type ecosystemAdapter struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Language    string   `json:"language"`
	Surfaces    []string `json:"surfaces"`
	Status      string   `json:"status"`
	Package     string   `json:"package"`
	Tests       string   `json:"tests"`
	Runner      string   `json:"runner"`
	Minimum     string   `json:"minimum,omitempty"`
	Description string   `json:"description,omitempty"`
}

type ecosystemCommunity struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Language string `json:"language,omitempty"`
	Surface  string `json:"surface,omitempty"`
	Status   string `json:"status"`
	Contact  string `json:"contact,omitempty"`
}

type ecosystemConformance struct {
	Command string `json:"command"`
	Catalog string `json:"catalog"`
}

// ValidateEcosystemCatalog checks the catalog schema and that every referenced
// repository path exists. Paths are relative to moduleRoot.
func ValidateEcosystemCatalog(moduleRoot string) error {
	path := filepath.Join(moduleRoot, "ecosystem", "catalog.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read ecosystem catalog: %w", err)
	}
	var cat ecosystemCatalog
	if err := json.Unmarshal(data, &cat); err != nil {
		return fmt.Errorf("parse ecosystem catalog: %w", err)
	}
	if cat.SchemaVersion != 1 {
		return fmt.Errorf("catalog schema_version=%d, want 1", cat.SchemaVersion)
	}
	if strings.TrimSpace(cat.Name) == "" {
		return errors.New("catalog name is empty")
	}
	if _, err := time.Parse("2006-01-02", cat.Updated); err != nil {
		return fmt.Errorf("catalog updated date %q: %w", cat.Updated, err)
	}
	surfaces := map[string]bool{}
	for i, s := range cat.Surfaces {
		if s.ID == "" || surfaces[s.ID] {
			return fmt.Errorf("surface %d has an empty or duplicate id %q", i, s.ID)
		}
		surfaces[s.ID] = true
		if s.Name == "" || s.Kind == "" {
			return fmt.Errorf("surface %q is missing name or kind", s.ID)
		}
		if !validStatus(s.Status) {
			return fmt.Errorf("surface %q has invalid status %q", s.ID, s.Status)
		}
		if len(s.Languages) == 0 {
			return fmt.Errorf("surface %q has no languages", s.ID)
		}
		if err := checkCatalogPath(moduleRoot, s.Docs, false); err != nil {
			return fmt.Errorf("surface %q docs: %w", s.ID, err)
		}
		if err := checkCatalogPath(moduleRoot, s.Entrypoint, false); err != nil {
			return fmt.Errorf("surface %q entrypoint: %w", s.ID, err)
		}
		for _, ex := range s.Examples {
			if err := checkCatalogPath(moduleRoot, ex, false); err != nil {
				return fmt.Errorf("surface %q example: %w", s.ID, err)
			}
		}
	}
	adapters := map[string]bool{}
	for i, a := range cat.Adapters {
		if a.ID == "" || adapters[a.ID] {
			return fmt.Errorf("adapter %d has an empty or duplicate id %q", i, a.ID)
		}
		adapters[a.ID] = true
		if a.Name == "" || a.Language == "" {
			return fmt.Errorf("adapter %q is missing name or language", a.ID)
		}
		if !validStatus(a.Status) {
			return fmt.Errorf("adapter %q has invalid status %q", a.ID, a.Status)
		}
		if len(a.Surfaces) == 0 {
			return fmt.Errorf("adapter %q does not name a surface", a.ID)
		}
		for _, s := range a.Surfaces {
			if !surfaces[s] {
				return fmt.Errorf("adapter %q references unknown surface %q", a.ID, s)
			}
		}
		for _, p := range []struct{ field, path string }{
			{"package", a.Package},
			{"tests", a.Tests},
		} {
			if err := checkCatalogPath(moduleRoot, p.path, false); err != nil {
				return fmt.Errorf("adapter %q %s: %w", a.ID, p.field, err)
			}
		}
		if strings.TrimSpace(a.Runner) == "" {
			return fmt.Errorf("adapter %q has no test runner command", a.ID)
		}
	}
	community := map[string]bool{}
	for i, c := range cat.Community {
		if c.ID == "" || community[c.ID] {
			return fmt.Errorf("community entry %d has an empty or duplicate id %q", i, c.ID)
		}
		community[c.ID] = true
		if c.Name == "" || c.URL == "" {
			return fmt.Errorf("community entry %q is missing name or url", c.ID)
		}
		if !validStatus(c.Status) {
			return fmt.Errorf("community entry %q has invalid status %q", c.ID, c.Status)
		}
		if c.Surface != "" && !surfaces[c.Surface] {
			return fmt.Errorf("community entry %q references unknown surface %q", c.ID, c.Surface)
		}
	}
	if strings.TrimSpace(cat.Conformance.Command) == "" {
		return errors.New("catalog conformance command is empty")
	}
	if err := checkCatalogPath(moduleRoot, cat.Conformance.Catalog, false); err != nil {
		return fmt.Errorf("catalog conformance catalog: %w", err)
	}
	return nil
}

func validStatus(status string) bool {
	switch status {
	case "stable", "official", "verified", "experimental", "planned":
		return true
	default:
		return false
	}
}

func checkCatalogPath(root, rel string, wantDir bool) error {
	if rel == "" {
		return errors.New("path is empty")
	}
	if i := strings.IndexByte(rel, '#'); i >= 0 {
		rel = rel[:i]
	}
	clean := filepath.Clean(rel)
	if filepath.IsAbs(clean) || clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path %q must be relative to the repository", rel)
	}
	info, err := os.Stat(filepath.Join(root, clean))
	if err != nil {
		return fmt.Errorf("%q: %w", rel, err)
	}
	if wantDir && !info.IsDir() {
		return fmt.Errorf("%q is not a directory", rel)
	}
	return nil
}
