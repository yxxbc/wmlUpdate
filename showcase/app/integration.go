package main

import (
	"fmt"
	"strings"
)

// Scenario describes one runnable WML Showcase demo scenario.
type Scenario struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	Summary       string `json:"summary"`
	FeedVersion   string `json:"feed_version"`
	TargetVersion string `json:"target_version"`

	installType string
	faultMode   string
}

var scenarios = []Scenario{
	{
		ID:            "normal",
		Title:         "正常更新（v1.0.0 → v2.0.0）",
		Summary:       "真实 SDK 检查签名清单，下载并校验制品，然后事务安装到临时目录并保留 data/** 用户数据。",
		FeedVersion:   "2.0.0",
		TargetVersion: "2.0.0",
		installType:   "directory",
	},
	{
		ID:            "uptodate",
		Title:         "已是最新版本",
		Summary:       "更新源发布 1.0.0，当前安装也是 1.0.0；检查只读完成并进入 UpToDate。",
		FeedVersion:   "1.0.0",
		TargetVersion: "1.0.0",
		installType:   "directory",
	},
	{
		ID:            "integrity",
		Title:         "制品校验失败（完整性）",
		Summary:       "清单签名正确且哈希指向正常制品，但更新源返回被篡改的字节；SHA-256 校验失败，目标目录不被触碰。",
		FeedVersion:   "2.0.0",
		TargetVersion: "2.0.0",
		installType:   "directory",
		faultMode:     "tampered",
	},
	{
		ID:            "rollback",
		Title:         "安装失败，确认旧版本可用",
		Summary:       "下载与校验真实完成；故障安装命令以非零状态退出且不修改目标；恢复阶段确认旧版本 1.0.0 仍完整，进入 RolledBack。",
		FeedVersion:   "2.0.0",
		TargetVersion: "2.0.0",
		installType:   "command",
		faultMode:     "fail",
	},
	{
		ID:            "recovery_failed",
		Title:         "安装失败且无法确认旧版本",
		Summary:       "故障安装命令先改写目标版本标记再失败；恢复阶段无法确认旧版本可用，进入 Failed 并保留错误原因。",
		FeedVersion:   "2.0.0",
		TargetVersion: "2.0.0",
		installType:   "command",
		faultMode:     "corrupt",
	},
}

func scenarioByID(id string) (Scenario, bool) {
	for _, s := range scenarios {
		if s.ID == id {
			return s, true
		}
	}
	return Scenario{}, false
}

func scenarioIDs() []string {
	out := make([]string, 0, len(scenarios))
	for _, s := range scenarios {
		out = append(out, s.ID)
	}
	return out
}

type ModuleDef struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

func moduleDefs() []ModuleDef {
	return []ModuleDef{
		{ID: "controller", Name: "Update Controller", Description: "负责统一更新流程、状态转换、任务取消、错误处理。"},
		{ID: "scheduler", Name: "Scheduler", Description: "启动检查、定时检查、手动检查、通道策略。默认关闭。"},
		{ID: "ui", Name: "UI Adapter", Description: "更新弹窗、进度、更新日志、通知和用户确认。"},
		{ID: "lifecycle", Name: "Lifecycle Adapter", Description: "等待应用退出、安装、重新启动、确认新版本。"},
		{ID: "integration", Name: "Integration Adapter", Description: "Go、Rust、Python、Node.js、Java、Ruby、Deno、Perl、Swift、C# 等宿主接入。"},
	}
}

// EcosystemInfo mirrors the integration priority table in docs/zh/kit.md.
type EcosystemInfo struct {
	Ecosystem   string `json:"ecosystem"`
	Integration string `json:"integration"`
	Priority    string `json:"priority"`
	Status      string `json:"status"`
	StatusLabel string `json:"status_label"`
	Note        string `json:"note,omitempty"`
}

func ecosystemMatrix() []EcosystemInfo {
	return []EcosystemInfo{
		{Ecosystem: "Go", Integration: "原生 SDK", Priority: "P0", Status: "available", StatusLabel: "可用", Note: "本演示实际使用的接入面"},
		{Ecosystem: "Rust", Integration: "Sidecar / NDJSON", Priority: "P0", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/rust 零依赖 NDJSON 适配器与一致性测试"},
		{Ecosystem: "Python", Integration: "Sidecar / NDJSON", Priority: "P1", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/python 适配器与一致性测试"},
		{Ecosystem: "Node.js", Integration: "Sidecar / HTTP / SSE", Priority: "P1", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/node 适配器与一致性测试"},
		{Ecosystem: "Java", Integration: "Sidecar / NDJSON", Priority: "P1", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/java 零依赖 NDJSON 适配器与一致性测试"},
		{Ecosystem: "Ruby", Integration: "Sidecar / NDJSON / HTTP", Priority: "P1", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/ruby 适配器（NDJSON + HTTP/SSE）与一致性测试"},
		{Ecosystem: "Deno", Integration: "Sidecar / NDJSON / HTTP", Priority: "P2", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/deno 适配器（NDJSON + HTTP/SSE）与一致性测试"},
		{Ecosystem: "Perl", Integration: "Sidecar / NDJSON", Priority: "P2", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/perl 零依赖 NDJSON 适配器与一致性测试"},
		{Ecosystem: "Swift", Integration: "Sidecar / NDJSON", Priority: "P2", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/swift 零依赖 NDJSON 适配器与一致性测试"},
		{Ecosystem: "C#", Integration: "Sidecar / NDJSON", Priority: "P1", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/csharp 零依赖 NDJSON 适配器与一致性测试"},
		{Ecosystem: "PHP", Integration: "Sidecar / NDJSON", Priority: "P2", Status: "verified", StatusLabel: "已验证", Note: "ecosystem/php 零依赖 NDJSON 适配器与一致性测试"},
		{Ecosystem: "Tauri", Integration: "Rust Adapter", Priority: "P2", Status: "planned", StatusLabel: "规划中", Note: "建立在 Rust 适配器之上"},
		{Ecosystem: "Electron", Integration: "Node Adapter", Priority: "P2", Status: "planned", StatusLabel: "规划中", Note: "建立在 Node.js 适配器之上"},
		{Ecosystem: "Wails", Integration: "Go SDK", Priority: "P2", Status: "available", StatusLabel: "可用", Note: "直接使用 Go SDK，无需额外适配器"},
		{Ecosystem: "Qt / GPUI", Integration: "Sidecar Adapter", Priority: "P2", Status: "planned", StatusLabel: "规划中", Note: "通过 sidecar / NDJSON 或本机 HTTP"},
	}
}

type StateInfo struct {
	ID       string   `json:"id"`
	Title    string   `json:"title"`
	Summary  string   `json:"summary"`
	Terminal bool     `json:"terminal"`
	Group    string   `json:"group"`
	Tone     string   `json:"tone"`
	Next     []string `json:"next,omitempty"`
}

// StateGroup is a presentational grouping defined once with the canonical
// state list so the UI never keeps its own copy of the state machine layout.
type StateGroup struct {
	Label  string   `json:"label"`
	States []string `json:"states"`
}

var stateOrder = []State{
	StateIdle, StateChecking, StateUpToDate, StateUpdateAvailable,
	StateAwaitingConsent, StateDownloading, StateVerifying, StateReadyToInstall,
	StateWaitingForExit, StateInstalling, StateRecovering, StateCompleted,
	StateRolledBack, StateFailed,
}

func stateGroups() []StateGroup {
	return []StateGroup{
		{Label: "检查", States: []string{
			string(StateIdle), string(StateChecking), string(StateUpToDate),
			string(StateUpdateAvailable), string(StateFailed),
		}},
		{Label: "确认与获取", States: []string{
			string(StateAwaitingConsent), string(StateDownloading),
			string(StateVerifying), string(StateReadyToInstall),
		}},
		{Label: "生命周期", States: []string{
			string(StateWaitingForExit), string(StateInstalling),
			string(StateRecovering), string(StateCompleted), string(StateRolledBack),
		}},
	}
}

func stateGroupLabel(st State) string {
	for _, g := range stateGroups() {
		for _, id := range g.States {
			if id == string(st) {
				return g.Label
			}
		}
	}
	return ""
}

func stateTone(st State) string {
	switch st {
	case StateIdle:
		return "idle"
	case StateChecking, StateDownloading, StateVerifying, StateInstalling:
		return "active"
	case StateUpToDate, StateCompleted:
		return "ok"
	case StateUpdateAvailable, StateAwaitingConsent, StateReadyToInstall:
		return "info"
	case StateWaitingForExit, StateRecovering, StateRolledBack:
		return "warn"
	case StateFailed:
		return "danger"
	default:
		return "idle"
	}
}

func stateInfos() []StateInfo {
	out := make([]StateInfo, 0, len(stateOrder))
	for _, st := range stateOrder {
		info := StateInfo{
			ID:       string(st),
			Title:    stateTitle(st),
			Summary:  stateSummary(st),
			Terminal: isTerminal(st),
			Group:    stateGroupLabel(st),
			Tone:     stateTone(st),
			Next:     allowedNext(st),
		}
		out = append(out, info)
	}
	return out
}

func stateTitle(st State) string {
	switch st {
	case StateIdle:
		return "空闲"
	case StateChecking:
		return "检查更新"
	case StateUpToDate:
		return "已是最新"
	case StateUpdateAvailable:
		return "发现新版本"
	case StateAwaitingConsent:
		return "等待用户确认"
	case StateDownloading:
		return "下载制品"
	case StateVerifying:
		return "校验制品"
	case StateReadyToInstall:
		return "准备安装"
	case StateWaitingForExit:
		return "等待应用退出"
	case StateInstalling:
		return "安装中"
	case StateRecovering:
		return "恢复确认"
	case StateCompleted:
		return "更新完成"
	case StateRolledBack:
		return "已恢复旧版本"
	case StateFailed:
		return "更新失败"
	default:
		return string(st)
	}
}

func stateSummary(st State) string {
	switch st {
	case StateIdle:
		return "空闲，等待手动、启动或定时检查请求。"
	case StateChecking:
		return "读取更新源并选择当前平台制品；Check 只读，不修改应用目录。"
	case StateUpToDate:
		return "当前版本不旧于发布版本，本次会话结束。"
	case StateUpdateAvailable:
		return "发现可用版本，保存检查快照，尚未请求用户确认。"
	case StateAwaitingConsent:
		return "等待用户决定；同意后下载，拒绝则回到 Idle。"
	case StateDownloading:
		return "下载更新制品，支持进度、限速、续传与取消。"
	case StateVerifying:
		return "校验签名来源、大小与 SHA-256；失败则进入 Failed。"
	case StateReadyToInstall:
		return "制品已通过校验，等待生命周期策略选择立即安装或等待应用退出。"
	case StateWaitingForExit:
		return "等待宿主应用退出后安装；真实宿主使用延迟 helper 或自身生命周期流程。"
	case StateInstalling:
		return "暂存、备份并事务交换目标目录，或执行安装命令。"
	case StateRecovering:
		return "安装失败后的恢复与版本确认；确认旧版本可用则 RolledBack，否则 Failed。"
	case StateCompleted:
		return "新版本已安装并确认，本次会话结束。"
	case StateRolledBack:
		return "安装未完成，已确认旧版本仍完整可用，本次会话结束。"
	case StateFailed:
		return "检查、校验或安装失败且无可确认结果，本次会话结束。"
	default:
		return ""
	}
}

func moduleDefByID(id string) ModuleDef {
	for _, m := range moduleDefs() {
		if m.ID == id {
			return m
		}
	}
	return ModuleDef{ID: id}
}

// buildStateDiagram derives the Mermaid source from the same transition table
// the controller enforces, keeping documentation, meta and runtime aligned.
func buildStateDiagram() string {
	var b strings.Builder
	b.WriteString("stateDiagram-v2\n")
	fmt.Fprintf(&b, "    [*] --> %s\n", StateIdle)
	for _, from := range stateOrder {
		for _, to := range allowedTransitions[from] {
			fmt.Fprintf(&b, "    %s --> %s\n", from, to)
		}
	}
	for _, st := range stateOrder {
		if isTerminal(st) {
			fmt.Fprintf(&b, "    %s --> [*]\n", st)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

var stateDiagramText = buildStateDiagram()
