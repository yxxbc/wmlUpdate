package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	wmlupdate "github.com/yxxbc/wmlUpdate"
)

// State is one node of the WML Kit update state machine.
type State string

const (
	StateIdle            State = "Idle"
	StateChecking        State = "Checking"
	StateUpToDate        State = "UpToDate"
	StateUpdateAvailable State = "UpdateAvailable"
	StateAwaitingConsent State = "AwaitingConsent"
	StateDownloading     State = "Downloading"
	StateVerifying       State = "Verifying"
	StateReadyToInstall  State = "ReadyToInstall"
	StateWaitingForExit  State = "WaitingForExit"
	StateInstalling      State = "Installing"
	StateRecovering      State = "Recovering"
	StateCompleted       State = "Completed"
	StateRolledBack      State = "RolledBack"
	StateFailed          State = "Failed"
)

var allowedTransitions = map[State][]State{
	StateIdle:            {StateChecking},
	StateChecking:        {StateUpToDate, StateUpdateAvailable, StateFailed},
	StateUpdateAvailable: {StateAwaitingConsent},
	StateAwaitingConsent: {StateDownloading, StateIdle},
	StateDownloading:     {StateVerifying},
	StateVerifying:       {StateReadyToInstall, StateFailed},
	StateReadyToInstall:  {StateWaitingForExit, StateInstalling},
	StateWaitingForExit:  {StateInstalling},
	StateInstalling:      {StateCompleted, StateRecovering},
	StateRecovering:      {StateRolledBack, StateFailed},
}

func canTransition(from, to State) bool {
	for _, next := range allowedTransitions[from] {
		if next == to {
			return true
		}
	}
	return false
}

func allowedNext(from State) []string {
	out := make([]string, 0, len(allowedTransitions[from]))
	for _, next := range allowedTransitions[from] {
		out = append(out, string(next))
	}
	return out
}

func isTerminal(st State) bool {
	switch st {
	case StateUpToDate, StateCompleted, StateRolledBack, StateFailed:
		return true
	default:
		return false
	}
}

var errConflict = errors.New("action is not allowed in the current state")

func conflictf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errConflict, fmt.Sprintf(format, args...))
}

type Transition struct {
	Time   time.Time `json:"time"`
	From   State     `json:"from"`
	To     State     `json:"to"`
	Reason string    `json:"reason,omitempty"`
}

type LogEntry struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Phase   string    `json:"phase,omitempty"`
	Message string    `json:"message"`
}

type ProgressView struct {
	Active  bool    `json:"active"`
	Phase   string  `json:"phase,omitempty"`
	Bytes   int64   `json:"bytes"`
	Total   int64   `json:"total"`
	Percent float64 `json:"percent"`
}

type AssetView struct {
	Name   string `json:"name"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Format string `json:"format,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

type UpdateView struct {
	CurrentVersion string    `json:"current_version"`
	Version        string    `json:"version"`
	Channel        string    `json:"channel,omitempty"`
	Source         string    `json:"source,omitempty"`
	Tag            string    `json:"tag,omitempty"`
	Notes          string    `json:"notes,omitempty"`
	PublishedAt    string    `json:"published_at,omitempty"`
	Mandatory      bool      `json:"mandatory,omitempty"`
	Prerelease     bool      `json:"prerelease,omitempty"`
	Asset          AssetView `json:"asset"`
}

type FailureView struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type ResultView struct {
	Status          string    `json:"status"`
	PreviousVersion string    `json:"previous_version,omitempty"`
	Version         string    `json:"version,omitempty"`
	Message         string    `json:"message"`
	At              time.Time `json:"at"`
}

type ActionFlags struct {
	Check        bool `json:"check"`
	Consent      bool `json:"consent"`
	Cancel       bool `json:"cancel"`
	InstallNow   bool `json:"install_now"`
	WaitExit     bool `json:"wait_exit"`
	SimulateExit bool `json:"simulate_exit"`
	Reset        bool `json:"reset"`
}

type LifecycleState struct {
	ExitCount        int
	ConfirmedVersion string
	ConfirmedAt      *time.Time
}

type LifecycleView struct {
	Simulated        bool       `json:"simulated"`
	ExitCount        int        `json:"exit_count"`
	ConfirmedVersion string     `json:"confirmed_version,omitempty"`
	ConfirmedAt      *time.Time `json:"confirmed_at,omitempty"`
	Status           string     `json:"status"`
}

type SchedulerView struct {
	Enabled         bool   `json:"enabled"`
	IntervalSeconds int    `json:"interval_seconds"`
	StartupCheck    bool   `json:"startup_check"`
	NextCheck       string `json:"next_check,omitempty"`
	Channel         string `json:"channel"`
}

type ModuleStatus struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Detail      string `json:"detail"`
}

type Snapshot struct {
	RunID            int            `json:"run_id"`
	State            State          `json:"state"`
	PreviousState    State          `json:"previous_state,omitempty"`
	Scenario         string         `json:"scenario"`
	ScenarioTitle    string         `json:"scenario_title"`
	CurrentVersion   string         `json:"current_version"`
	InstalledVersion string         `json:"installed_version,omitempty"`
	TargetVersion    string         `json:"target_version,omitempty"`
	Channel          string         `json:"channel"`
	FeedURL          string         `json:"feed_url"`
	TargetPath       string         `json:"target_path"`
	StateDir         string         `json:"state_dir"`
	Update           *UpdateView    `json:"update,omitempty"`
	Progress         ProgressView   `json:"progress"`
	Result           *ResultView    `json:"result,omitempty"`
	Failure          *FailureView   `json:"failure,omitempty"`
	Transitions      []Transition   `json:"transitions"`
	Logs             []LogEntry     `json:"logs"`
	Actions          ActionFlags    `json:"actions"`
	Lifecycle        LifecycleView  `json:"lifecycle"`
	Scheduler        SchedulerView  `json:"scheduler"`
	Modules          []ModuleStatus `json:"modules"`
	Terminal         bool           `json:"terminal"`
	UpdatedAt        time.Time      `json:"updated_at"`
}

// Controller owns one update session state machine backed by the public SDK.
type Controller struct {
	mu          sync.Mutex
	ws          *Workspace
	scheduler   *Scheduler
	subscribers map[chan struct{}]struct{}

	closed           bool
	runID            int
	state            State
	prev             State
	scenario         string
	currentVersion   string
	installedVersion string

	transitions []Transition
	logs        []LogEntry
	progress    ProgressView
	updateInfo  *UpdateView
	result      *ResultView
	failure     *FailureView
	lifecycle   LifecycleState

	updater      *wmlupdate.Updater
	checked      *wmlupdate.Update
	busy         bool
	activeCancel context.CancelFunc
	updatedAt    time.Time

	wg sync.WaitGroup
}

const (
	maxLogEntries      = 240
	maxTransitionsSeen = 200
)

// NewController creates a controller and seeds the workspace at Idle.
func NewController(ws *Workspace, scenarioID string) (*Controller, error) {
	sc, ok := scenarioByID(scenarioID)
	if !ok {
		return nil, fmt.Errorf("unknown scenario %q", scenarioID)
	}
	current, err := ws.Reset()
	if err != nil {
		return nil, err
	}
	c := &Controller{
		ws:               ws,
		subscribers:      map[chan struct{}]struct{}{},
		state:            StateIdle,
		scenario:         sc.ID,
		currentVersion:   current,
		installedVersion: current,
		updatedAt:        time.Now().UTC(),
	}
	c.logEntryLocked("info", "", "开始演示会话："+sc.Title)
	return c, nil
}

// SetScheduler attaches the optional scheduler for snapshot status reporting.
func (c *Controller) SetScheduler(s *Scheduler) {
	c.mu.Lock()
	c.scheduler = s
	c.mu.Unlock()
}

func (c *Controller) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

func (c *Controller) logEntryLocked(kind, phase, message string) {
	entry := LogEntry{Time: time.Now().UTC(), Kind: kind, Phase: phase, Message: message}
	c.logs = append(c.logs, entry)
	if len(c.logs) > maxLogEntries {
		c.logs = append([]LogEntry(nil), c.logs[len(c.logs)-maxLogEntries:]...)
	}
	c.updatedAt = entry.Time
}

func (c *Controller) transitionLocked(to State, reason string) bool {
	from := c.state
	if from == to {
		return true
	}
	if !canTransition(from, to) {
		c.logEntryLocked("error", "state", fmt.Sprintf("非法状态转换：%s → %s（%s）", from, to, reason))
		c.notifyLocked()
		return false
	}
	c.prev = from
	c.state = to
	tr := Transition{Time: time.Now().UTC(), From: from, To: to, Reason: reason}
	c.transitions = append(c.transitions, tr)
	if len(c.transitions) > maxTransitionsSeen {
		c.transitions = append([]Transition(nil), c.transitions[len(c.transitions)-maxTransitionsSeen:]...)
	}
	msg := string(from) + " → " + string(to)
	if reason != "" {
		msg += " · " + reason
	}
	c.logs = append(c.logs, LogEntry{Time: tr.Time, Kind: "state", Message: msg})
	if len(c.logs) > maxLogEntries {
		c.logs = append([]LogEntry(nil), c.logs[len(c.logs)-maxLogEntries:]...)
	}
	c.updatedAt = tr.Time
	c.notifyLocked()
	return true
}

func (c *Controller) notifyLocked() {
	for ch := range c.subscribers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Notify wakes SSE subscribers after an out-of-band change (scheduler config).
func (c *Controller) Notify() {
	c.mu.Lock()
	c.updatedAt = time.Now().UTC()
	c.notifyLocked()
	c.mu.Unlock()
}

// Subscribe returns a change notification channel and its cleanup function.
func (c *Controller) Subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	c.mu.Lock()
	c.subscribers[ch] = struct{}{}
	c.mu.Unlock()
	return ch, func() {
		c.mu.Lock()
		delete(c.subscribers, ch)
		c.mu.Unlock()
	}
}

func (c *Controller) closeUpdaterLocked() {
	if c.updater != nil {
		c.updater.Close()
		c.updater = nil
	}
	c.checked = nil
}

func codeOf(err error) string {
	if err == nil {
		return ""
	}
	// Core can surface context cancellation while acquiring the per-app lock
	// as "locked"; cancellation is a distinct, stable code for the UI.
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "cancelled"
	}
	code := wmlupdate.Code(err)
	if code == "" {
		return "internal"
	}
	return code
}

func viewFromUpdate(upd *wmlupdate.Update) *UpdateView {
	if upd == nil {
		return nil
	}
	v := &UpdateView{
		CurrentVersion: upd.CurrentVersion,
		Version:        upd.Version,
		Channel:        upd.Channel,
		Source:         upd.Source,
		Tag:            upd.Tag,
		Notes:          upd.Notes,
		Mandatory:      upd.Mandatory,
		Prerelease:     upd.Prerelease,
		Asset: AssetView{
			Name: upd.Asset.Name, OS: upd.Asset.OS, Arch: upd.Asset.Arch,
			Format: upd.Asset.Format, SHA256: upd.Asset.SHA256, Size: upd.Asset.Size,
		},
	}
	if !upd.PublishedAt.IsZero() {
		v.PublishedAt = upd.PublishedAt.UTC().Format(time.RFC3339)
	}
	return v
}

// Reset discards the current session and starts a new one in Idle.
func (c *Controller) Reset(scenarioID string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return conflictf("controller is closed")
	}
	if c.busy || (c.state != StateIdle && !isTerminal(c.state)) {
		return conflictf("cannot reset while state is %s", c.state)
	}
	if scenarioID == "" {
		scenarioID = c.scenario
	}
	sc, ok := scenarioByID(scenarioID)
	if !ok {
		return fmt.Errorf("unknown scenario %q", scenarioID)
	}
	c.closeUpdaterLocked()
	current, err := c.ws.Reset()
	if err != nil {
		return fmt.Errorf("reset workspace: %w", err)
	}
	c.runID++
	c.state = StateIdle
	c.prev = ""
	c.scenario = sc.ID
	c.currentVersion = current
	c.installedVersion = current
	c.transitions = nil
	c.logs = nil
	c.progress = ProgressView{}
	c.updateInfo = nil
	c.result = nil
	c.failure = nil
	c.lifecycle = LifecycleState{}
	c.busy = false
	c.activeCancel = nil
	c.updatedAt = time.Now().UTC()
	c.logEntryLocked("info", "", "开始演示会话："+sc.Title)
	c.notifyLocked()
	return nil
}

// StartCheck begins a read-only check. source is manual, startup or scheduler.
func (c *Controller) StartCheck(source string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return conflictf("controller is closed")
	}
	if c.busy || c.state != StateIdle {
		return conflictf("check is only allowed in Idle (current state %s)", c.state)
	}
	if source == "" {
		source = "manual"
	}
	c.runID++
	r := c.runID
	c.busy = true
	c.progress = ProgressView{}
	c.result = nil
	c.failure = nil
	c.updateInfo = nil
	c.transitionLocked(StateChecking, "检查更新（"+source+"）")
	ctx, cancel := context.WithCancel(context.Background())
	c.activeCancel = cancel
	scenario := c.scenario
	current := c.currentVersion
	c.wg.Add(1)
	go c.runCheck(ctx, r, scenario, current)
	return nil
}

func (c *Controller) runCheck(ctx context.Context, r int, scenarioID, current string) {
	defer c.wg.Done()
	sc, ok := scenarioByID(scenarioID)
	if !ok {
		c.finishCheckError(r, fmt.Errorf("unknown scenario %q", scenarioID))
		return
	}
	cfg, err := c.ws.ConfigFor(sc, "download")
	if err != nil {
		c.finishCheckError(r, err)
		return
	}
	u, err := wmlupdate.New(wmlupdate.Options{
		Config:         cfg,
		BaseDir:        c.ws.Root,
		CurrentVersion: current,
		Events: func(e wmlupdate.Event) {
			c.handleCheckEvent(r, e)
		},
	})
	if err != nil {
		c.finishCheckError(r, err)
		return
	}
	update, err := u.Check(ctx)
	if err != nil {
		u.Close()
		c.finishCheckError(r, err)
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runID != r {
		u.Close()
		return
	}
	c.busy = false
	c.activeCancel = nil
	if !update.Available {
		u.Close()
		c.currentVersion = update.CurrentVersion
		c.installedVersion = update.CurrentVersion
		c.result = &ResultView{
			Status:          "up_to_date",
			PreviousVersion: update.CurrentVersion,
			Version:         update.Version,
			Message:         "当前版本已是最新",
			At:              time.Now().UTC(),
		}
		c.transitionLocked(StateUpToDate, "当前版本已是最新")
		return
	}
	c.updater = u
	c.checked = update
	c.updateInfo = viewFromUpdate(update)
	c.transitionLocked(StateUpdateAvailable, "发现新版本 "+update.Version)
	c.transitionLocked(StateAwaitingConsent, "等待用户确认")
}

func (c *Controller) finishCheckError(r int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runID != r {
		return
	}
	c.busy = false
	c.activeCancel = nil
	code := codeOf(err)
	c.failure = &FailureView{Code: code, Message: err.Error()}
	c.result = nil
	c.logEntryLocked("error", "error", fmt.Sprintf("检查失败 [%s]：%v", code, err))
	if c.state == StateChecking {
		c.transitionLocked(StateFailed, "检查失败："+code)
	}
	c.notifyLocked()
}

func (c *Controller) handleCheckEvent(r int, e wmlupdate.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runID != r {
		return
	}
	switch e.Type {
	case wmlupdate.EventProgress:
		if e.Phase == "download" {
			c.progress = ProgressView{
				Active:  c.state == StateDownloading || c.busy,
				Phase:   "download",
				Bytes:   e.Bytes,
				Total:   e.Total,
				Percent: e.Percent,
			}
			c.updatedAt = time.Now().UTC()
			c.notifyLocked()
		}
	case wmlupdate.EventWarning:
		if e.Message != "" {
			c.logEntryLocked("warning", e.Phase, e.Message)
		}
		c.notifyLocked()
	case wmlupdate.EventLog:
		if e.Message != "" {
			c.logEntryLocked("log", e.Phase, e.Message)
		}
		if e.Phase == "verify" && c.state == StateDownloading {
			c.transitionLocked(StateVerifying, "校验制品")
		} else {
			c.notifyLocked()
		}
	}
}

// Consent resolves AwaitingConsent. Approving starts Downloading; declining
// returns to Idle as shown in the state diagram.
func (c *Controller) Consent(approve bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return conflictf("controller is closed")
	}
	if c.state != StateAwaitingConsent || c.updater == nil || c.checked == nil {
		return conflictf("consent is only allowed in AwaitingConsent (current state %s)", c.state)
	}
	if !approve {
		c.closeUpdaterLocked()
		c.updateInfo = nil
		c.result = nil
		c.failure = nil
		c.progress = ProgressView{}
		c.transitionLocked(StateIdle, "用户选择稍后更新")
		return nil
	}
	total := int64(0)
	if c.updateInfo != nil {
		total = c.updateInfo.Asset.Size
	}
	c.busy = true
	c.progress = ProgressView{Active: true, Phase: "download", Total: total}
	c.transitionLocked(StateDownloading, "用户同意更新")
	ctx, cancel := context.WithCancel(context.Background())
	c.activeCancel = cancel
	r := c.runID
	u := c.updater
	checked := c.checked
	c.wg.Add(1)
	go c.runDownload(ctx, r, u, checked)
	return nil
}

func (c *Controller) runDownload(ctx context.Context, r int, u *wmlupdate.Updater, checked *wmlupdate.Update) {
	defer c.wg.Done()
	res, err := u.Apply(ctx, checked, wmlupdate.ApplyOptions{})

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runID != r {
		return
	}
	c.busy = false
	c.activeCancel = nil
	if err != nil {
		c.progress.Active = false
		c.checked = nil
		c.closeUpdaterLocked()
		code := codeOf(err)
		if c.state == StateDownloading {
			c.transitionLocked(StateVerifying, "下载阶段结束，进入校验/结果判定")
		}
		if c.state == StateVerifying {
			c.failure = &FailureView{Code: code, Message: fmt.Sprintf("下载或校验失败：%v", err)}
			c.result = nil
			c.logEntryLocked("error", "error", fmt.Sprintf("下载或校验失败 [%s]：%v", code, err))
			c.transitionLocked(StateFailed, "校验或下载失败："+code)
		}
		c.notifyLocked()
		return
	}
	if res != nil && res.Status != wmlupdate.StatusDownloaded {
		// External installs always return StatusDownloaded; treat anything else
		// as an unexpected result rather than pretending verification passed.
		c.progress.Active = false
		c.checked = nil
		c.closeUpdaterLocked()
		if c.state == StateDownloading {
			c.transitionLocked(StateVerifying, "下载阶段结束，进入校验/结果判定")
		}
		if c.state == StateVerifying {
			c.failure = &FailureView{Code: "internal", Message: fmt.Sprintf("意外的下载结果状态：%s", res.Status)}
			c.logEntryLocked("error", "verify", c.failure.Message)
			c.transitionLocked(StateFailed, "下载结果不符合预期")
		}
		c.notifyLocked()
		return
	}
	if c.state == StateDownloading {
		c.transitionLocked(StateVerifying, "校验通过")
	}
	c.progress = ProgressView{Active: false, Phase: "verify", Bytes: c.progress.Total, Total: c.progress.Total, Percent: 100}
	if c.updateInfo != nil {
		c.progress.Total = c.updateInfo.Asset.Size
		c.progress.Bytes = c.progress.Total
	}
	c.checked = nil
	c.closeUpdaterLocked()
	c.transitionLocked(StateReadyToInstall, "校验通过，等待生命周期决策")
	c.notifyLocked()
}

// ReadyInstallNow takes ReadyToInstall -> Installing.
func (c *Controller) ReadyInstallNow() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return conflictf("controller is closed")
	}
	if c.state != StateReadyToInstall {
		return conflictf("install_now is only allowed in ReadyToInstall (current state %s)", c.state)
	}
	c.transitionLocked(StateInstalling, "选择立即安装")
	c.beginInstallLocked()
	return nil
}

// ReadyWaitExit takes ReadyToInstall -> WaitingForExit.
func (c *Controller) ReadyWaitExit() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return conflictf("controller is closed")
	}
	if c.state != StateReadyToInstall {
		return conflictf("wait_exit is only allowed in ReadyToInstall (current state %s)", c.state)
	}
	c.transitionLocked(StateWaitingForExit, "等待应用退出后安装")
	return nil
}

// SimulateExit takes WaitingForExit -> Installing for the web demo.
func (c *Controller) SimulateExit() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return conflictf("controller is closed")
	}
	if c.state != StateWaitingForExit {
		return conflictf("simulate_exit is only allowed in WaitingForExit (current state %s)", c.state)
	}
	c.lifecycle.ExitCount++
	c.transitionLocked(StateInstalling, "模拟应用退出，开始安装")
	c.beginInstallLocked()
	return nil
}

func (c *Controller) beginInstallLocked() {
	c.busy = true
	ctx, cancel := context.WithCancel(context.Background())
	c.activeCancel = cancel
	r := c.runID
	scenarioID := c.scenario
	prev := c.currentVersion
	c.wg.Add(1)
	go c.runInstall(ctx, r, scenarioID, prev)
}

func (c *Controller) runInstall(ctx context.Context, r int, scenarioID, prev string) {
	defer c.wg.Done()
	sc, ok := scenarioByID(scenarioID)
	if !ok {
		c.finishInstall(r, prev, nil, fmt.Errorf("unknown scenario %q", scenarioID))
		return
	}
	cfg, err := c.ws.ConfigFor(sc, "install")
	if err != nil {
		c.finishInstall(r, prev, nil, err)
		return
	}
	u, err := wmlupdate.New(wmlupdate.Options{
		Config:         cfg,
		BaseDir:        c.ws.Root,
		CurrentVersion: prev,
		Events: func(e wmlupdate.Event) {
			c.handleInstallEvent(r, e)
		},
	})
	if err != nil {
		c.finishInstall(r, prev, nil, err)
		return
	}
	defer u.Close()

	update, err := u.Check(ctx)
	if err != nil {
		c.finishInstall(r, prev, nil, err)
		return
	}
	if !update.Available {
		c.finishInstall(r, prev, nil, fmt.Errorf("更新源未返回可安装版本：%s", update.Version))
		return
	}
	res, err := u.Apply(ctx, update, wmlupdate.ApplyOptions{})
	if err != nil {
		c.finishInstall(r, prev, nil, err)
		return
	}
	if res.Status != wmlupdate.StatusUpdated {
		c.finishInstall(r, prev, nil, fmt.Errorf("安装结果状态为 %s，期望 %s", res.Status, wmlupdate.StatusUpdated))
		return
	}
	c.finishInstall(r, prev, res, nil)
}

func (c *Controller) handleInstallEvent(r int, e wmlupdate.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runID != r {
		return
	}
	switch e.Type {
	case wmlupdate.EventProgress:
		if e.Phase == "download" {
			c.progress = ProgressView{
				Active: c.busy, Phase: "download",
				Bytes: e.Bytes, Total: e.Total, Percent: e.Percent,
			}
			c.updatedAt = time.Now().UTC()
			c.notifyLocked()
		}
	case wmlupdate.EventWarning:
		if e.Message != "" {
			c.logEntryLocked("warning", e.Phase, e.Message)
		}
		c.notifyLocked()
	case wmlupdate.EventLog:
		if e.Message != "" {
			c.logEntryLocked("log", e.Phase, e.Message)
		}
		c.notifyLocked()
	}
}

func (c *Controller) finishInstall(r int, prev string, res *wmlupdate.Result, installErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.runID != r {
		return
	}
	c.busy = false
	c.activeCancel = nil
	c.progress.Active = false

	if installErr == nil && res != nil {
		current, readErr := c.ws.ReadInstalledVersion()
		if readErr != nil || current != res.Version {
			installErr = fmt.Errorf("安装后版本确认失败：磁盘版本 %q（读取错误：%v），期望 %q", current, readErr, res.Version)
			res = nil
		} else {
			c.currentVersion = res.Version
			c.installedVersion = res.Version
			now := time.Now().UTC()
			c.lifecycle.ConfirmedVersion = res.Version
			c.lifecycle.ConfirmedAt = &now
			c.result = &ResultView{
				Status:          "updated",
				PreviousVersion: prev,
				Version:         res.Version,
				Message:         "新版本已安装并确认",
				At:              now,
			}
			c.failure = nil
			c.progress = ProgressView{Active: false, Phase: "install", Percent: 100}
			c.logEntryLocked("info", "lifecycle", "确认新版本 "+res.Version)
			c.transitionLocked(StateCompleted, "安装完成并确认版本 "+res.Version)
			return
		}
	}

	code := codeOf(installErr)
	if code == "" || code == "internal" || code == "no_update" {
		code = "install"
	}
	if c.state == StateInstalling {
		c.transitionLocked(StateRecovering, "安装失败，进入恢复确认")
	}
	if c.state != StateRecovering {
		c.failure = &FailureView{Code: code, Message: fmt.Sprintf("安装失败：%v", installErr)}
		c.logEntryLocked("error", "recover", c.failure.Message)
		c.notifyLocked()
		return
	}

	current, readErr := c.ws.ReadInstalledVersion()
	if readErr == nil && current != "" && current == prev {
		c.installedVersion = current
		c.currentVersion = current
		now := time.Now().UTC()
		c.lifecycle.ConfirmedVersion = current
		c.lifecycle.ConfirmedAt = &now
		msg := fmt.Sprintf("安装失败，但已确认旧版本 %s 仍可用：%v", prev, installErr)
		c.result = &ResultView{
			Status:          "rolled_back",
			PreviousVersion: prev,
			Version:         current,
			Message:         msg,
			At:              now,
		}
		c.failure = nil
		c.logEntryLocked("warning", "recover", msg)
		c.transitionLocked(StateRolledBack, "已确认旧版本仍可用")
		return
	}
	msg := fmt.Sprintf("安装失败且无法确认旧版本可用：%v", installErr)
	if readErr != nil {
		msg += fmt.Sprintf("；读取版本标记失败：%v", readErr)
	} else {
		msg += fmt.Sprintf("；当前版本标记：%q", current)
	}
	c.installedVersion = current
	c.failure = &FailureView{Code: code, Message: msg}
	c.result = nil
	c.logEntryLocked("error", "recover", msg)
	c.transitionLocked(StateFailed, "恢复无法确认可用版本")
}

// Cancel requests cooperative cancellation for an active check/download/verify.
func (c *Controller) Cancel() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return conflictf("controller is closed")
	}
	switch c.state {
	case StateChecking, StateDownloading, StateVerifying:
	default:
		return conflictf("cancel is not available in state %s", c.state)
	}
	if c.activeCancel == nil {
		return conflictf("no active task to cancel")
	}
	c.logEntryLocked("warning", "cancel", "已请求取消当前任务（状态保持到 SDK 返回）")
	c.activeCancel()
	c.notifyLocked()
	return nil
}

// Close cancels running work, waits for SDK calls to stop and releases clients.
func (c *Controller) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	if c.activeCancel != nil {
		c.activeCancel()
		c.activeCancel = nil
	}
	c.mu.Unlock()

	c.wg.Wait()

	c.mu.Lock()
	c.closeUpdaterLocked()
	c.busy = false
	c.notifyLocked()
	c.mu.Unlock()
}

// Snapshot returns a serializable copy of the current demo state.
func (c *Controller) Snapshot() Snapshot {
	c.mu.Lock()
	sc, _ := scenarioByID(c.scenario)
	feedURL := ""
	if u, err := c.ws.feedURL(c.scenario); err == nil {
		feedURL = u
	}
	snap := Snapshot{
		RunID:            c.runID,
		State:            c.state,
		PreviousState:    c.prev,
		Scenario:         c.scenario,
		ScenarioTitle:    sc.Title,
		CurrentVersion:   c.currentVersion,
		InstalledVersion: c.installedVersion,
		TargetVersion:    sc.TargetVersion,
		Channel:          c.ws.Channel,
		FeedURL:          feedURL,
		TargetPath:       c.ws.Target,
		StateDir:         c.ws.StateDir,
		Progress:         c.progress,
		Transitions:      append([]Transition(nil), c.transitions...),
		Logs:             append([]LogEntry(nil), c.logs...),
		Terminal:         isTerminal(c.state),
		UpdatedAt:        c.updatedAt,
	}
	if c.updateInfo != nil {
		v := *c.updateInfo
		snap.Update = &v
	}
	if c.result != nil {
		v := *c.result
		snap.Result = &v
	}
	if c.failure != nil {
		v := *c.failure
		snap.Failure = &v
	}
	lifecycle := c.lifecycle
	lifecycleView := LifecycleView{
		Simulated:        true,
		ExitCount:        lifecycle.ExitCount,
		ConfirmedVersion: lifecycle.ConfirmedVersion,
		Status:           c.lifecycleStatusLocked(),
	}
	if lifecycle.ConfirmedAt != nil {
		t := *lifecycle.ConfirmedAt
		lifecycleView.ConfirmedAt = &t
	}
	snap.Lifecycle = lifecycleView

	actions := ActionFlags{}
	if !c.closed {
		switch c.state {
		case StateIdle:
			actions.Check = true
		case StateAwaitingConsent:
			actions.Consent = true
		case StateChecking, StateDownloading, StateVerifying:
			actions.Cancel = c.activeCancel != nil
		case StateReadyToInstall:
			actions.InstallNow = true
			actions.WaitExit = true
		case StateWaitingForExit:
			actions.SimulateExit = true
		}
		if !c.busy && (c.state == StateIdle || isTerminal(c.state)) {
			actions.Reset = true
		}
	}
	snap.Actions = actions
	scheduler := c.scheduler
	c.mu.Unlock()

	var schedView SchedulerView
	if scheduler != nil {
		schedView = scheduler.View()
	}
	snap.Scheduler = schedView
	snap.Modules = buildModuleStatuses(snap)
	return snap
}

func (c *Controller) lifecycleStatusLocked() string {
	switch c.state {
	case StateReadyToInstall:
		return "等待选择：立即安装或等待应用退出"
	case StateWaitingForExit:
		return "等待应用退出（演示模拟）"
	case StateInstalling:
		return "正在安装（演示中不退出进程）"
	case StateRecovering:
		return "正在恢复并确认版本"
	case StateCompleted:
		return "已确认新版本 " + c.lifecycle.ConfirmedVersion
	case StateRolledBack:
		return "已确认旧版本 " + c.lifecycle.ConfirmedVersion
	case StateFailed:
		return "无法确认可用版本"
	default:
		if c.lifecycle.ConfirmedVersion != "" {
			return "已确认版本 " + c.lifecycle.ConfirmedVersion
		}
		return "就绪（退出与重启为演示模拟）"
	}
}

func buildModuleStatuses(snap Snapshot) []ModuleStatus {
	defs := moduleDefs()
	out := make([]ModuleStatus, 0, len(defs))
	for _, def := range defs {
		ms := ModuleStatus{ID: def.ID, Name: def.Name, Description: def.Description}
		switch def.ID {
		case "controller":
			ms.Status = string(snap.State)
			ms.Detail = fmt.Sprintf("历史 %d 次状态转换 · %s", len(snap.Transitions), ifElse(snap.Terminal, "会话已结束", "会话进行中"))
		case "scheduler":
			if snap.Scheduler.Enabled {
				ms.Status = "已启用"
				detail := fmt.Sprintf("每 %s · 通道 %s", durationLabel(snap.Scheduler.IntervalSeconds), snap.Scheduler.Channel)
				if snap.Scheduler.NextCheck != "" {
					detail += " · 下次 " + snap.Scheduler.NextCheck
				}
				ms.Detail = detail
			} else {
				ms.Status = "默认关闭"
				ms.Detail = "手动检查始终可用 · 通道 " + snap.Scheduler.Channel
			}
		case "ui":
			ms.Status = "SSE 已桥接"
			ms.Detail = "确认、进度、日志与通知由页面适配器呈现"
		case "lifecycle":
			ms.Status = snap.Lifecycle.Status
			detail := "退出与重启为演示模拟"
			if snap.Lifecycle.ConfirmedVersion != "" {
				detail = "已确认版本 " + snap.Lifecycle.ConfirmedVersion + " · 退出与重启为演示模拟"
			}
			if snap.Lifecycle.ExitCount > 0 {
				detail += fmt.Sprintf(" · 模拟退出 %d 次", snap.Lifecycle.ExitCount)
			}
			ms.Detail = detail
		case "integration":
			ms.Status = "Go 原生 SDK · P0"
			ms.Detail = "本机 HTTP + SSE 驱动页面；Tauri / Electron / Qt 等规划见生态矩阵"
		}
		out = append(out, ms)
	}
	return out
}

func ifElse(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

func durationLabel(seconds int) string {
	switch {
	case seconds >= 3600 && seconds%3600 == 0:
		return fmt.Sprintf("%d 小时", seconds/3600)
	case seconds >= 60 && seconds%60 == 0:
		return fmt.Sprintf("%d 分钟", seconds/60)
	default:
		return fmt.Sprintf("%d 秒", seconds)
	}
}
