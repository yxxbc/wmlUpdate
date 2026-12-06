package source

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/release"
	"github.com/yxxbc/wmlUpdate/internal/version"
)

// Bound metadata discovery separately from the much longer download timeout.
const newestTimeout = 8 * time.Second

// CandidateProvider exposes independent results so the engine can select a
// release only after checking platform and artifact eligibility.
type CandidateProvider interface {
	FetchCandidates(ctx context.Context) ([]Candidate, error)
}

// Candidate is the outcome of one configured source, in configuration order.
type Candidate struct {
	Release *release.Release
	Err     error
}

type newestProvider struct{ *chainProvider }

func (p *newestProvider) Name() string { return "newest" }

func (p *newestProvider) FetchCandidates(ctx context.Context) ([]Candidate, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	budget, cancel := context.WithTimeout(ctx, newestTimeout)
	defer cancel()
	type result struct {
		index int
		Candidate
	}
	// Config caps the number of children. Each worker sends exactly once, even
	// if the budget has expired and the caller is no longer receiving.
	done := make(chan result, len(p.sources))
	for i, provider := range p.sources {
		go func() {
			rel, err := provider.Fetch(budget)
			if err == nil && rel == nil {
				err = ErrNoRelease
			}
			if err != nil {
				err = fmt.Errorf("source %d (%s): %w", i+1, provider.Name(), err)
			} else {
				applyAssetMirrors(rel, p.cfg.Source.AssetMirrors)
			}
			done <- result{i, Candidate{Release: rel, Err: err}}
		}()
	}
	out := make([]Candidate, len(p.sources))
	for i := range out {
		out[i].Err = fmt.Errorf("source %d (%s): %w", i+1, p.sources[i].Name(), context.DeadlineExceeded)
	}
	for range out {
		select {
		case r := <-done:
			out[r.index] = r.Candidate
		case <-budget.Done():
			// Keep completed responses even if the timer and result became
			// ready together. Unfinished slots remain deadline failures.
			for {
				select {
				case r := <-done:
					out[r.index] = r.Candidate
				default:
					return out, ctx.Err()
				}
			}
		}
	}
	return out, ctx.Err()
}

// Fetch is the provider's metadata-only selection. The engine normally uses
// FetchCandidates to additionally check the eligible asset on each release.
func (p *newestProvider) Fetch(ctx context.Context) (*release.Release, error) {
	candidates, err := p.FetchCandidates(ctx)
	if err != nil {
		return nil, err
	}
	var best *release.Release
	var failures []error
	for _, candidate := range candidates {
		if candidate.Err != nil {
			failures = append(failures, candidate.Err)
			continue
		}
		if best == nil || candidate.Release.Version.Compare(best.Version) > 0 {
			best = candidate.Release
		}
	}
	if best == nil {
		return nil, errors.Join(append([]error{ErrNoRelease}, failures...)...)
	}
	return best, nil
}

// FallbackReleases queries mirrors within the same discovery budget. Only
// same-version releases are returned; the engine still verifies matching hashes.
func (p *newestProvider) FallbackReleases(ctx context.Context, target version.Version) ([]*release.Release, error) {
	candidates, err := p.FetchCandidates(ctx)
	if err != nil {
		return nil, err
	}
	var out []*release.Release
	for _, candidate := range candidates {
		if candidate.Err == nil && candidate.Release.Version.Compare(target) == 0 {
			out = append(out, candidate.Release)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no fallback source offers version %s", target)
	}
	return out, nil
}
