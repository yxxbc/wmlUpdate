package source

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/release"
	"github.com/yxxbc/wmlUpdate/internal/version"
)

const (
	mirrorInitialScore   = 100
	mirrorSuccessReward  = 20
	mirrorFailurePenalty = 25
)

type mirrorEntry struct {
	provider Provider
	key      string
	label    string
	order    int
}

// mirrorsProvider keeps a pool of leaf sources ordered by persisted health.
// It only changes availability: the selected release and its SHA-256 remain the
// contract, exactly like a chain or static mirror list.
type mirrorsProvider struct {
	base
	entries []mirrorEntry
	health  *mirrorHealthStore
	now     func() time.Time
}

func (p *mirrorsProvider) Name() string { return "mirrors" }

func (p *mirrorsProvider) clock() time.Time {
	if p.now != nil {
		return p.now()
	}
	return time.Now()
}

func (p *mirrorsProvider) healthSettings() (int, time.Duration) {
	threshold := p.cfg.Source.Health.FailureThreshold
	if threshold <= 0 {
		threshold = config.DefaultMirrorFailureThreshold
	}
	cooldown := p.cfg.Source.Health.Cooldown.Value()
	if cooldown <= 0 {
		cooldown = config.DefaultMirrorCooldown
	}
	return threshold, cooldown
}

type mirrorChoice struct {
	mirrorEntry
	health   mirrorHealthEntry
	halfOpen bool
}

func (p *mirrorsProvider) orderedChoices(now time.Time) []mirrorChoice {
	states := p.health.snapshot(p.entries)
	var eligible []mirrorChoice
	var cooling []mirrorChoice
	for _, entry := range p.entries {
		state := states[entry.key]
		choice := mirrorChoice{mirrorEntry: entry, health: state}
		if !state.CooldownUntil.IsZero() && now.Before(state.CooldownUntil) {
			cooling = append(cooling, choice)
			continue
		}
		// Cooldown elapsed: allow one half-open probe before normal ordering.
		// A failed probe repopulates cooldown; a success clears it and begins
		// score recovery.
		choice.halfOpen = !state.CooldownUntil.IsZero()
		eligible = append(eligible, choice)
	}
	sortMirrorChoices(eligible)
	if len(eligible) > 0 {
		return eligible
	}
	// If every mirror is cooling, probe the one closest to recovery instead of
	// reporting a permanent outage. A failed probe extends its cooldown.
	if len(cooling) > 0 {
		sort.SliceStable(cooling, func(i, j int) bool {
			a, b := cooling[i], cooling[j]
			if !a.health.CooldownUntil.Equal(b.health.CooldownUntil) {
				return a.health.CooldownUntil.Before(b.health.CooldownUntil)
			}
			if a.health.Score != b.health.Score {
				return a.health.Score > b.health.Score
			}
			return a.order < b.order
		})
		cooling[0].halfOpen = true
		return cooling[:1]
	}
	return nil
}

func sortMirrorChoices(choices []mirrorChoice) {
	sort.SliceStable(choices, func(i, j int) bool {
		a, b := choices[i], choices[j]
		if a.halfOpen != b.halfOpen {
			return a.halfOpen
		}
		if a.health.Score != b.health.Score {
			return a.health.Score > b.health.Score
		}
		if a.health.Failures != b.health.Failures {
			return a.health.Failures < b.health.Failures
		}
		if !a.health.LastSuccess.Equal(b.health.LastSuccess) {
			return a.health.LastSuccess.After(b.health.LastSuccess)
		}
		return a.order < b.order
	})
}

func (p *mirrorsProvider) Fetch(ctx context.Context) (*release.Release, error) {
	choices := p.orderedChoices(p.clock())
	if len(choices) == 0 {
		return nil, errors.New("mirror pool has no usable sources")
	}
	threshold, cooldown := p.healthSettings()
	var failures []string
	noRelease := 0
	for _, choice := range choices {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel, err := choice.provider.Fetch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, ErrNoRelease) {
				noRelease++
				p.health.recordSuccess(choice.key, choice.label, p.clock())
				continue
			}
			p.health.recordFailure(choice.key, choice.label, p.clock(), threshold, cooldown)
			failures = append(failures, fmt.Sprintf("%s: %v", choice.label, err))
			continue
		}
		if rel == nil {
			p.health.recordFailure(choice.key, choice.label, p.clock(), threshold, cooldown)
			failures = append(failures, fmt.Sprintf("%s: empty release", choice.label))
			continue
		}
		p.health.recordSuccess(choice.key, choice.label, p.clock())
		applyAssetMirrors(rel, p.cfg.Source.AssetMirrors)
		return rel, nil
	}
	if len(failures) > 0 {
		return nil, fmt.Errorf("all %d attempted mirror sources failed: %s", len(choices), strings.Join(failures, "; "))
	}
	if noRelease > 0 {
		return nil, fmt.Errorf("no matching release found across %d mirror sources: %w", len(choices), ErrNoRelease)
	}
	return nil, ErrNoRelease
}

// FallbackReleases returns same-version releases from the remaining healthy
// mirrors after an artifact download fails. The engine still verifies the
// original SHA-256.
func (p *mirrorsProvider) FallbackReleases(ctx context.Context, target version.Version) ([]*release.Release, error) {
	choices := p.orderedChoices(p.clock())
	if len(choices) == 0 {
		return nil, errors.New("mirror pool has no usable sources")
	}
	threshold, cooldown := p.healthSettings()
	var out []*release.Release
	var failures []string
	for _, choice := range choices {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel, err := choice.provider.Fetch(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(err, ErrNoRelease) {
				p.health.recordSuccess(choice.key, choice.label, p.clock())
				continue
			}
			p.health.recordFailure(choice.key, choice.label, p.clock(), threshold, cooldown)
			failures = append(failures, fmt.Sprintf("%s: %v", choice.label, err))
			continue
		}
		if rel == nil {
			p.health.recordFailure(choice.key, choice.label, p.clock(), threshold, cooldown)
			failures = append(failures, fmt.Sprintf("%s: empty release", choice.label))
			continue
		}
		p.health.recordSuccess(choice.key, choice.label, p.clock())
		if rel.Version.Compare(target) != 0 {
			continue
		}
		applyAssetMirrors(rel, p.cfg.Source.AssetMirrors)
		out = append(out, rel)
	}
	if len(out) > 0 {
		return out, nil
	}
	if len(failures) > 0 {
		return nil, fmt.Errorf("no fallback release for %s: %s", target, strings.Join(failures, "; "))
	}
	return nil, fmt.Errorf("no fallback mirror offers version %s", target)
}

func mirrorSourceKey(sc config.SourceConfig) string {
	parts := []string{sc.Type}
	switch sc.Type {
	case "github":
		parts = append(parts,
			strings.ToLower(strings.TrimSpace(sc.APIBase)),
			strings.ToLower(strings.TrimSpace(sc.Owner)),
			strings.ToLower(strings.TrimSpace(sc.Repo)),
		)
	case "static":
		urls := append([]string(nil), sc.ManifestURLs...)
		if len(urls) == 0 && sc.ManifestURL != "" {
			urls = []string{sc.ManifestURL}
		}
		sort.Strings(urls)
		parts = append(parts, urls...)
	default:
		parts = append(parts, sc.Type)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func mirrorSourceLabel(sc config.SourceConfig) string {
	switch sc.Type {
	case "github":
		return "github:" + sc.Owner + "/" + sc.Repo
	case "static":
		urls := sc.ManifestURLs
		if len(urls) == 0 && sc.ManifestURL != "" {
			urls = []string{sc.ManifestURL}
		}
		if len(urls) > 0 {
			return "static:" + hostOf(urls[0])
		}
		return "static mirror"
	default:
		return sc.Type
	}
}

func newMirrorsProvider(cfg *config.Config, sc config.SourceConfig, base base, client *http.Client, cache *metadataCache) (*mirrorsProvider, error) {
	p := &mirrorsProvider{
		base:   base,
		health: newMirrorHealthStore(cache.dir),
		now:    time.Now,
	}
	for i, childCfg := range sc.Sources {
		provider, err := newProvider(cfg, childCfg, client, cache)
		if err != nil {
			return nil, fmt.Errorf("source.sources[%d]: %w", i, err)
		}
		p.entries = append(p.entries, mirrorEntry{
			provider: provider,
			key:      mirrorSourceKey(childCfg),
			label:    mirrorSourceLabel(childCfg),
			order:    i,
		})
	}
	if len(p.entries) == 0 {
		return nil, errors.New("mirror pool has no sources")
	}
	return p, nil
}
