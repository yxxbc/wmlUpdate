package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/yxxbc/wmlUpdate/internal/adapter"
	"github.com/yxxbc/wmlUpdate/internal/config"
	"github.com/yxxbc/wmlUpdate/internal/event"
	"github.com/yxxbc/wmlUpdate/internal/state"
	"github.com/yxxbc/wmlUpdate/internal/version"
)

type backendKind int

const (
	backendNative backendKind = iota
	backendAdapter
)

type adapterEntry struct {
	cfg       config.ManagerAdapterConfig
	transport *adapter.Transport
}

type adapterRegistry struct {
	entries []*adapterEntry
}

func newAdapterRegistry(cfgs []config.ManagerAdapterConfig) (*adapterRegistry, error) {
	reg := &adapterRegistry{}
	for _, cfg := range cfgs {
		if !cfg.Enabled {
			continue
		}
		tr, err := adapter.NewTransport(adapter.Config{
			ID:      cfg.ID,
			Command: cfg.Command,
			Args:    cfg.Args,
			Env:     cfg.Env,
			Timeout: cfg.Timeout.Value(),
		})
		if err != nil {
			reg.Close()
			return nil, err
		}
		reg.entries = append(reg.entries, &adapterEntry{cfg: cfg, transport: tr})
	}
	return reg, nil
}

func (r *adapterRegistry) Close() {
	if r == nil {
		return
	}
	for _, entry := range r.entries {
		_ = entry.transport.Close()
	}
}

func (r *adapterRegistry) empty() bool {
	return r == nil || len(r.entries) == 0
}

type adapterRoute struct {
	entry      *adapterEntry
	descriptor adapter.Descriptor
	owner      ManagerInfo
}

type route struct {
	kind backendKind
	adapterRoute
}

type adapterSnapshot struct {
	adapterID  string
	manager    ManagerInfo
	descriptor adapter.Descriptor
	candidate  adapter.Candidate
	plan       adapter.Plan
	planRaw    json.RawMessage
	expiresAt  time.Time
	consumed   atomic.Bool
}

var adapterOperationSeq atomic.Uint64

func newOperationID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return "wml-op-" + hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("wml-op-%d-%d", time.Now().UnixNano(), adapterOperationSeq.Add(1))
}

func (e *Engine) nowFunc() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

func adapterFailure(code, adapterID, message string) error {
	return &Error{Code: code, Err: &adapter.Error{
		Code:          code,
		AdapterID:     adapterID,
		Message:       message,
		StateModified: "no",
	}}
}

func adapterUnsupportedFailure(adapterID, message string) error {
	return adapterFailure(adapter.CodeUnsupported, adapterID, message)
}

func adapterConflictFailure(adapterID, message string) error {
	return adapterFailure(adapter.CodeConflict, adapterID, message)
}

func (e *Engine) mapAdapterError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return wrap("cancelled", err)
	}
	var ae *adapter.Error
	if errors.As(err, &ae) {
		code := ae.Code
		if code == "" {
			code = adapter.CodeFailed
		}
		return &Error{Code: code, Err: ae}
	}
	return err
}

func (e *Engine) mapAdapterApplyError(ctx context.Context, r adapterRoute, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		var ae *adapter.Error
		if errors.As(err, &ae) {
			copy := *ae
			if copy.AdapterID == "" {
				copy.AdapterID = r.entry.cfg.ID
			}
			if copy.StateModified == "" {
				copy.StateModified = "unknown"
			}
			if copy.AdapterCode == "cancelled" || copy.AdapterCode == "canceled" {
				return &Error{Code: "cancelled", Err: &copy}
			}
			return &Error{Code: copy.Code, Err: &copy}
		}
		return wrap("cancelled", err)
	}
	var ae *adapter.Error
	if errors.As(err, &ae) {
		copy := *ae
		if copy.AdapterID == "" {
			copy.AdapterID = r.entry.cfg.ID
		}
		if copy.StateModified == "" {
			copy.StateModified = "unknown"
		}
		code := copy.Code
		if code == "" {
			code = adapter.CodeFailed
		}
		if copy.AdapterCode == "cancelled" || copy.AdapterCode == "canceled" {
			code = "cancelled"
		}
		return &Error{Code: code, Err: &copy}
	}
	return e.mapAdapterError(err)
}

// AdapterErrorDetails extracts additive adapter failure metadata from err.
type AdapterErrorDetails struct {
	AdapterID     string
	AdapterCode   string
	Retryable     bool
	StateModified string
	Message       string
}

func AdapterErrorDetailsOf(err error) (AdapterErrorDetails, bool) {
	var ae *adapter.Error
	if !errors.As(err, &ae) {
		return AdapterErrorDetails{}, false
	}
	return AdapterErrorDetails{
		AdapterID:     ae.AdapterID,
		AdapterCode:   ae.AdapterCode,
		Retryable:     ae.Retryable,
		StateModified: ae.StateModified,
		Message:       ae.Message,
	}, true
}

func (e *Engine) adapterEventCallback() adapter.EventCallback {
	return func(ev adapter.Event) {
		switch ev.Type {
		case "progress":
			e.sink.Emit(event.Event{
				Type:    event.TypeProgress,
				Phase:   ev.Phase,
				Percent: ev.Percent,
			})
		case "log":
			e.sink.Emit(event.Event{Type: event.TypeLog, Phase: "adapter", Message: ev.Message})
		case "warning":
			e.sink.Emit(event.Event{Type: event.TypeWarning, Phase: "adapter", Message: ev.Message})
		}
	}
}

func (e *Engine) emitAdapterWarning(format string, args ...any) {
	e.sink.Emit(event.Event{Type: event.TypeWarning, Phase: "adapter", Message: fmt.Sprintf(format, args...)})
}

// selectRoute resolves the execution backend while preserving legacy
// ownership behavior exactly when no adapter is enabled.
func (e *Engine) selectRoute(ctx context.Context, mutation bool) (route, error) {
	i := e.cfg.Install
	if i.UpdatePolicy == "disabled" {
		return route{}, fail("updates_disabled", "updates disabled by install policy")
	}
	if i.UpdatePolicy == "self" {
		return route{kind: backendNative}, nil
	}
	hasAdapters := !e.adapters.empty()
	if !hasAdapters {
		if !mutation {
			return route{kind: backendNative}, nil
		}
		var owner ManagerInfo
		switch i.UpdatePolicy {
		case "managed":
			name := strings.TrimSpace(i.Manager)
			if name == "" {
				name = "external package manager"
			}
			owner = managerInfoFor(name)
		case "auto":
			info, err := e.detectOwnershipInfo(ctx)
			if err != nil {
				return route{}, err
			}
			if info.ID == "" {
				return route{kind: backendNative}, nil
			}
			owner = info
		default:
			return route{kind: backendNative}, nil
		}
		return route{}, wrap("package_managed", &ManagedError{Manager: owner.Name})
	}

	var owner ManagerInfo
	managed := false
	switch i.UpdatePolicy {
	case "managed":
		name := strings.TrimSpace(i.Manager)
		if name == "" {
			name = "external package manager"
		}
		owner = managerInfoFor(name)
		managed = true
	case "auto":
		info, err := e.detectOwnershipInfo(ctx)
		if err != nil {
			return route{}, err
		}
		if info.ID != "" {
			owner = info
			managed = true
		}
	default:
		return route{kind: backendNative}, nil
	}
	if !managed || owner.ID == "" {
		return route{kind: backendNative}, nil
	}
	matched, err := e.matchAdapter(ctx, owner)
	if err != nil {
		return route{}, err
	}
	if matched != nil {
		return route{kind: backendAdapter, adapterRoute: *matched}, nil
	}
	if mutation {
		return route{}, wrap("package_managed", &ManagedError{Manager: owner.Name})
	}
	return route{kind: backendNative}, nil
}

func sameManager(a, b ManagerInfo) bool {
	if a.ID != "" && b.ID != "" && a.ID == b.ID {
		return true
	}
	return a.Name != "" && b.Name != "" && a.Name == b.Name
}

func (e *Engine) matchAdapter(ctx context.Context, owner ManagerInfo) (*adapterRoute, error) {
	var matches []*adapterRoute
	var firstErr error
	for _, entry := range e.adapters.entries {
		desc, err := entry.transport.Describe(ctx)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			if ctx.Err() != nil {
				break
			}
			continue
		}
		hit := false
		for _, id := range desc.ManagerIDs {
			if id == owner.ID || id == owner.Name {
				hit = true
				break
			}
		}
		if hit {
			matches = append(matches, &adapterRoute{entry: entry, descriptor: desc, owner: owner})
		}
	}
	if len(matches) > 1 {
		ids := make([]string, 0, len(matches))
		for _, m := range matches {
			ids = append(ids, m.entry.cfg.ID)
		}
		return nil, adapterFailure(adapter.CodeConflict, "", fmt.Sprintf("multiple adapters match manager %q: %s", owner.ID, strings.Join(ids, ", ")))
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if firstErr != nil {
		return nil, e.mapAdapterError(firstErr)
	}
	return nil, nil
}

func (e *Engine) checkAdapter(ctx context.Context, r adapterRoute, requested version.Version) (*Check, error) {
	desc := r.descriptor
	if !desc.Capabilities.Discover || !desc.Capabilities.Plan {
		return nil, adapterFailure(adapter.CodeUnsupported, r.entry.cfg.ID, "adapter does not support discover and plan")
	}
	installPath := ""
	if target, err := e.cfg.ResolveInstallPath(e.platform); err == nil {
		installPath = target
	} else if e.cfg.Install.Type == "file" || e.cfg.Install.Type == "directory" {
		return nil, wrap("config", err)
	}
	targets := []string{e.cfg.AppID}
	discover := adapter.DiscoverRequest{
		AppID:          e.cfg.AppID,
		CurrentVersion: requested.String(),
		Targets:        targets,
		InstallPath:    installPath,
		Channel:        e.cfg.Channel,
	}
	candidates, err := r.entry.transport.Discover(ctx, discover, e.adapterEventCallback())
	if err != nil {
		return nil, e.mapAdapterError(err)
	}
	if len(candidates) > 1 {
		return nil, adapterFailure(adapter.CodeProtocol, r.entry.cfg.ID, "discover returned multiple candidates for a single-application route")
	}
	if len(candidates) == 0 {
		res := &Result{
			Status:         StatusUpToDate,
			CurrentVersion: requested.String(),
			LatestVersion:  requested.String(),
			Channel:        e.cfg.Channel,
			Backend:        backendInfoFor(r, ""),
		}
		return &Check{
			Result:  res,
			Current: requested,
			adapter: &adapterSnapshot{adapterID: r.entry.cfg.ID, manager: r.owner, descriptor: desc},
		}, nil
	}
	candidate := candidates[0]
	declared := false
	for _, id := range desc.ManagerIDs {
		if id == candidate.ManagerID {
			declared = true
			break
		}
	}
	if !declared {
		return nil, adapterFailure(adapter.CodeProtocol, r.entry.cfg.ID, fmt.Sprintf("candidate manager_id %q is not declared by the adapter", candidate.ManagerID))
	}
	if candidate.ManagerID != r.owner.ID && candidate.ManagerID != r.owner.Name {
		return nil, adapterFailure(adapter.CodeProtocol, r.entry.cfg.ID, fmt.Sprintf("candidate manager_id %q does not match owner %q", candidate.ManagerID, r.owner.ID))
	}
	curVer, err1 := version.Parse(candidate.CurrentVersion)
	availVer, err2 := version.Parse(candidate.AvailableVersion)
	if err1 != nil || err2 != nil {
		return nil, adapterFailure(adapter.CodeProtocol, r.entry.cfg.ID, "candidate versions are not valid SemVer")
	}
	if availVer.Compare(curVer) <= 0 {
		res := &Result{
			Status:         StatusUpToDate,
			CurrentVersion: candidate.CurrentVersion,
			LatestVersion:  candidate.AvailableVersion,
			Channel:        firstString(candidate.Channel, e.cfg.Channel),
			Backend:        backendInfoFor(r, candidate.ManagerID),
			Target:         &TargetInfo{TargetID: candidate.TargetID, Version: candidate.CurrentVersion},
		}
		return &Check{
			Result:  res,
			Current: curVer,
			adapter: &adapterSnapshot{
				adapterID:  r.entry.cfg.ID,
				manager:    r.owner,
				descriptor: desc,
				candidate:  candidate,
			},
		}, nil
	}
	planReq := adapter.PlanRequest{
		TargetID:        candidate.TargetID,
		CurrentVersion:  candidate.CurrentVersion,
		Candidate:       candidate,
		NativeReference: candidate.NativeReference,
	}
	plan, planRaw, err := r.entry.transport.Plan(ctx, planReq, e.adapterEventCallback())
	if err != nil {
		return nil, e.mapAdapterError(err)
	}
	now := e.nowFunc()
	if err := validatePlanForCandidate(r, candidate, plan, now); err != nil {
		return nil, err
	}
	expiry, err := plan.Expiry()
	if err != nil {
		return nil, adapterFailure(adapter.CodeProtocol, r.entry.cfg.ID, "plan expires_at is invalid")
	}
	planTarget := plan.Targets[0]
	res := &Result{
		Status:         StatusUpdateAvailable,
		CurrentVersion: candidate.CurrentVersion,
		LatestVersion:  candidate.AvailableVersion,
		Channel:        firstString(candidate.Channel, e.cfg.Channel),
		Notes:          candidate.Summary,
		Backend:        backendInfoFor(r, candidate.ManagerID),
		Target: &TargetInfo{
			TargetID:  candidate.TargetID,
			PackageID: planTarget.PackageID,
			Version:   candidate.AvailableVersion,
		},
		Plan: planInfoFromAdapter(plan),
	}
	snap := &adapterSnapshot{
		adapterID:  r.entry.cfg.ID,
		manager:    r.owner,
		descriptor: desc,
		candidate:  candidate,
		plan:       plan,
		planRaw:    append(json.RawMessage(nil), planRaw...),
		expiresAt:  expiry,
	}
	return &Check{Result: res, Current: curVer, adapter: snap}, nil
}

func validatePlanForCandidate(r adapterRoute, candidate adapter.Candidate, plan adapter.Plan, now time.Time) error {
	if !r.descriptor.Capabilities.ScopedUpdate {
		return adapterFailure(adapter.CodeUnsupported, r.entry.cfg.ID, "adapter does not support scoped single-application updates")
	}
	expiry, err := plan.Expiry()
	if err != nil {
		return adapterFailure(adapter.CodeProtocol, r.entry.cfg.ID, "plan expires_at is invalid")
	}
	if !now.Before(expiry) {
		return adapterFailure(adapter.CodePlanExpired, r.entry.cfg.ID, "update plan has expired")
	}
	if len(plan.Targets) != 1 {
		return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "plan must contain exactly one target for a single-application update")
	}
	target := plan.Targets[0]
	if target.TargetID != candidate.TargetID || target.AvailableVersion != candidate.AvailableVersion {
		return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "plan target does not match the checked candidate")
	}
	allowed := map[string]bool{
		target.TargetID:  true,
		target.PackageID: true,
	}
	for _, ch := range plan.Changes {
		allowed[ch.PackageID] = true
	}
	targetChange := false
	for _, ch := range plan.Changes {
		if ch.PackageID == target.PackageID {
			if targetChange {
				return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "plan contains duplicate changes for the target package")
			}
			if ch.Action != "upgrade" && ch.Action != "install" {
				return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, fmt.Sprintf("target change action %q is not allowed", ch.Action))
			}
			if ch.To != "" && ch.To != target.AvailableVersion {
				return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "target change version does not match the plan target")
			}
			targetChange = true
			continue
		}
		if ch.Action != "upgrade" && ch.Action != "install" {
			return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, fmt.Sprintf("extra change action %q for %s is not allowed", ch.Action, ch.PackageID))
		}
		if len(ch.RequiredBy) == 0 {
			return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, fmt.Sprintf("extra change for %s has no required_by attribution", ch.PackageID))
		}
		for _, ref := range ch.RequiredBy {
			if !allowed[ref] {
				return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, fmt.Sprintf("extra change for %s references unknown package %q", ch.PackageID, ref))
			}
		}
	}
	if !targetChange {
		return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "plan has no change for the requested target package")
	}
	// Every extra change must be reachable from the requested target through
	// required_by links; cycles among extra changes alone are rejected.
	reachable := map[string]bool{target.TargetID: true, target.PackageID: true}
	for progress := true; progress; {
		progress = false
		for _, ch := range plan.Changes {
			if ch.PackageID == target.PackageID || reachable[ch.PackageID] {
				continue
			}
			for _, ref := range ch.RequiredBy {
				if reachable[ref] {
					reachable[ch.PackageID] = true
					progress = true
					break
				}
			}
		}
	}
	for _, ch := range plan.Changes {
		if ch.PackageID != target.PackageID && !reachable[ch.PackageID] {
			return adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, fmt.Sprintf("extra change for %s is not attributable to the requested target", ch.PackageID))
		}
	}
	return nil
}

func backendInfoFor(r adapterRoute, managerID string) *BackendInfo {
	if managerID == "" {
		managerID = r.owner.ID
	}
	return &BackendInfo{Type: "package_manager", ID: r.entry.cfg.ID, ManagerID: managerID}
}

func planInfoFromAdapter(p adapter.Plan) *PlanInfo {
	out := &PlanInfo{
		PlanID:            p.PlanID,
		ExpiresAt:         p.ExpiresAt,
		DownloadSize:      p.DownloadSize,
		RequiresPrivilege: p.RequiresPrivilege,
		Warnings:          append([]string{}, p.Warnings...),
	}
	out.Targets = make([]PlanTarget, 0, len(p.Targets))
	for _, t := range p.Targets {
		out.Targets = append(out.Targets, PlanTarget{
			TargetID: t.TargetID, PackageID: t.PackageID,
			CurrentVersion: t.CurrentVersion, AvailableVersion: t.AvailableVersion,
		})
	}
	out.Changes = make([]PlanChange, 0, len(p.Changes))
	for _, c := range p.Changes {
		out.Changes = append(out.Changes, PlanChange{
			PackageID: c.PackageID, Action: c.Action, From: c.From, To: c.To,
			RequiredBy: append([]string(nil), c.RequiredBy...), Reason: c.Reason,
		})
	}
	return out
}

func firstString(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

func (e *Engine) applyAdapterLocked(ctx context.Context, r adapterRoute, chk *Check, st *state.State) (*Result, error) {
	snap := chk.adapter
	if snap == nil || snap.plan.PlanID == "" {
		return nil, fail("no_update", "checked adapter plan is missing")
	}
	if snap.adapterID != r.entry.cfg.ID || !sameManager(snap.manager, r.owner) {
		return nil, adapterFailure(adapter.CodeConflict, r.entry.cfg.ID, "adapter backend changed between check and apply")
	}
	if !r.descriptor.Capabilities.Apply || !r.descriptor.Capabilities.ScopedUpdate {
		return nil, adapterFailure(adapter.CodeUnsupported, r.entry.cfg.ID, "adapter does not support scoped apply")
	}
	now := e.nowFunc()
	if !now.Before(snap.expiresAt) {
		return nil, adapterFailure(adapter.CodePlanExpired, r.entry.cfg.ID, "update plan has expired; run Check again")
	}
	if !snap.consumed.CompareAndSwap(false, true) {
		return nil, adapterFailure(adapter.CodePlanConsumed, r.entry.cfg.ID, "checked update plan was already applied; run Check again")
	}
	opID := newOperationID()
	applyRes, err := r.entry.transport.Apply(ctx, opID, snap.planRaw, e.adapterEventCallback())
	if err != nil {
		return nil, e.mapAdapterApplyError(ctx, r, err)
	}
	planTarget := snap.plan.Targets[0]
	if applyRes.TargetID != "" && applyRes.TargetID != snap.candidate.TargetID {
		return nil, adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "adapter applied a different target_id than the checked plan")
	}
	if applyRes.PackageID != "" && applyRes.PackageID != planTarget.PackageID {
		return nil, adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "adapter applied a different package_id than the checked plan")
	}
	if applyRes.Version != "" && applyRes.Version != snap.candidate.AvailableVersion {
		return nil, adapterFailure(adapter.CodePlanInvalid, r.entry.cfg.ID, "adapter reported a different version than the checked plan")
	}
	for _, warning := range applyRes.Warnings {
		e.emitAdapterWarning("%s", warning)
	}
	op := applyRes.OperationID
	if op == "" {
		op = opID
	}
	planInfo := planInfoFromAdapter(snap.plan)
	backend := backendInfoFor(r, snap.candidate.ManagerID)
	now = e.nowFunc()
	if applyRes.Status == "up_to_date" {
		res := &Result{
			Status:         StatusUpToDate,
			CurrentVersion: snap.candidate.CurrentVersion,
			LatestVersion:  snap.candidate.CurrentVersion,
			Channel:        e.cfg.Channel,
			Backend:        backend,
			Target: &TargetInfo{
				TargetID:  snap.candidate.TargetID,
				PackageID: planTarget.PackageID,
				Version:   snap.candidate.CurrentVersion,
			},
			Plan:        planInfo,
			OperationID: op,
		}
		e.recordCheck(st)
		if err := e.store.Save(st); err != nil {
			e.emitAdapterWarning("adapter reported up to date but state could not be saved: %v", err)
		}
		return res, nil
	}
	versionString := snap.candidate.AvailableVersion
	if applyRes.Version != "" {
		versionString = applyRes.Version
	}
	previous := snap.candidate.CurrentVersion
	if applyRes.PreviousVersion != "" {
		previous = applyRes.PreviousVersion
	}
	res := &Result{
		Status:          StatusUpdated,
		CurrentVersion:  versionString,
		PreviousVersion: previous,
		LatestVersion:   versionString,
		Channel:         e.cfg.Channel,
		Notes:           snap.candidate.Summary,
		Backend:         backend,
		Target: &TargetInfo{
			TargetID:  snap.candidate.TargetID,
			PackageID: planTarget.PackageID,
			Version:   versionString,
		},
		Plan:        planInfo,
		OperationID: op,
	}
	st.InstalledVersion = versionString
	st.Channel = e.cfg.Channel
	st.LastCheck = now
	st.LastUpdate = &state.Record{
		Version:         versionString,
		PreviousVersion: previous,
		InstalledAt:     now,
		Strategy:        "package_manager",
		BackendType:     "package_manager",
		AdapterID:       r.entry.cfg.ID,
		ManagerID:       snap.candidate.ManagerID,
		TargetID:        snap.candidate.TargetID,
		PackageID:       planTarget.PackageID,
		OperationID:     op,
	}
	if err := e.store.Save(st); err != nil {
		e.emitAdapterWarning("adapter update succeeded but state could not be saved: %v", err)
	}
	return res, nil
}

func (e *Engine) updateAdapter(ctx context.Context, r adapterRoute, opts UpdateOptions) (*Result, error) {
	if opts.Defer || len(opts.WaitPIDs) > 0 {
		return nil, adapterFailure(adapter.CodeUnsupported, r.entry.cfg.ID, "deferred apply is not supported by package manager adapters")
	}
	lk, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Release()
	st, mgr, err := e.loadForWrite()
	if err != nil {
		return nil, err
	}
	if err := e.recover(mgr); err != nil {
		return nil, err
	}
	current, err := e.resolveCurrent(opts.CurrentVersion, st)
	if err != nil {
		return nil, err
	}
	chk, err := e.checkAdapter(ctx, r, current)
	if err != nil {
		return nil, err
	}
	if chk.Result.Status == StatusUpToDate {
		e.recordCheck(st)
		if err := e.store.Save(st); err != nil {
			e.emitAdapterWarning("adapter check succeeded but state could not be saved: %v", err)
		}
		return chk.Result, nil
	}
	return e.applyAdapterLocked(ctx, r, chk, st)
}

func (e *Engine) rollbackAdapter(ctx context.Context, r adapterRoute) (*Result, error) {
	if !r.descriptor.Capabilities.Rollback {
		return nil, adapterFailure(adapter.CodeUnsupported, r.entry.cfg.ID, "adapter does not support rollback")
	}
	lk, err := e.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer lk.Release()
	st, mgr, err := e.loadForWrite()
	if err != nil {
		return nil, err
	}
	if err := e.recover(mgr); err != nil {
		return nil, err
	}
	current := st.InstalledVersion
	req := adapter.RollbackRequest{CurrentVersion: current}
	if st.LastUpdate != nil && st.LastUpdate.Strategy == "package_manager" {
		req.TargetID = st.LastUpdate.TargetID
		req.PackageID = st.LastUpdate.PackageID
		if st.LastUpdate.Version != "" {
			req.CurrentVersion = st.LastUpdate.Version
		}
	}
	res, err := r.entry.transport.Rollback(ctx, req, e.adapterEventCallback())
	if err != nil {
		return nil, e.mapAdapterApplyError(ctx, r, err)
	}
	for _, warning := range res.Warnings {
		e.emitAdapterWarning("%s", warning)
	}
	now := e.nowFunc()
	newVersion := res.Version
	if newVersion == "" {
		newVersion = current
	}
	managerID := r.owner.ID
	if st.LastUpdate != nil && st.LastUpdate.Strategy == "package_manager" && st.LastUpdate.ManagerID != "" {
		managerID = st.LastUpdate.ManagerID
	}
	backend := backendInfoFor(r, managerID)
	target := &TargetInfo{TargetID: req.TargetID, PackageID: req.PackageID, Version: newVersion}
	if res.Version != "" {
		st.InstalledVersion = res.Version
		st.LastUpdate = &state.Record{
			Version:         res.Version,
			PreviousVersion: current,
			InstalledAt:     now,
			Strategy:        "package_manager",
			BackendType:     "package_manager",
			AdapterID:       r.entry.cfg.ID,
			ManagerID:       backend.ManagerID,
			TargetID:        req.TargetID,
			PackageID:       req.PackageID,
			OperationID:     res.OperationID,
		}
		if err := e.store.Save(st); err != nil {
			e.emitAdapterWarning("rollback succeeded but state could not be saved: %v", err)
		}
	}
	return &Result{
		Status:          StatusRolledBack,
		PreviousVersion: current,
		CurrentVersion:  newVersion,
		Channel:         e.cfg.Channel,
		Backend:         backend,
		Target:          target,
		OperationID:     res.OperationID,
	}, nil
}
