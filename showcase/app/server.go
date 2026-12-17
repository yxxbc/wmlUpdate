// Package main is WML Showcase, a standalone interactive demo of the WML Kit
// integration modules and update state machine. It uses only the public WML
// Update Go SDK and runs entirely against ephemeral local files and loopback
// HTTP.
package main

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

//go:embed web/index.html
var indexHTML []byte

func newToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// Server is the loopback HTTP + SSE UI adapter for the demo.
type Server struct {
	ctrl  *Controller
	sched *Scheduler
	ws    *Workspace
	token string
	mux   *http.ServeMux
}

func NewServer(ctrl *Controller, sched *Scheduler, ws *Workspace, token string) *Server {
	s := &Server{ctrl: ctrl, sched: sched, ws: ws, token: token, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /{$}", s.handleIndex)
	s.mux.HandleFunc("GET /api/state", s.handleState)
	s.mux.HandleFunc("GET /api/meta", s.handleMeta)
	s.mux.HandleFunc("GET /api/events", s.handleEvents)
	s.mux.HandleFunc("POST /api/action", s.handleAction)
	return s
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Security-Policy",
			"default-src 'self'; style-src 'self' 'unsafe-inline'; "+
				"script-src 'self' 'unsafe-inline'; img-src 'self' data:; "+
				"connect-src 'self'; base-uri 'none'; frame-ancestors 'none'")

		token := strings.TrimSpace(r.Header.Get("X-Showcase-Token"))
		if token == "" {
			token = r.URL.Query().Get("token")
		}
		if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSON(w, http.StatusUnauthorized, map[string]any{
					"error": map[string]string{"code": "unauthorized", "message": "invalid or missing showcase token"},
				})
			} else {
				h.Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("请使用终端打印的带 token 的本机地址打开 WML Showcase。\n"))
			}
			return
		}
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexHTML)
}

func (s *Server) handleState(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.ctrl.Snapshot())
}

type metaResponse struct {
	Name         string          `json:"name"`
	Tagline      string          `json:"tagline"`
	Scenarios    []Scenario      `json:"scenarios"`
	States       []StateInfo     `json:"states"`
	StateGroups  []StateGroup    `json:"state_groups"`
	Modules      []ModuleDef     `json:"modules"`
	Ecosystems   []EcosystemInfo `json:"ecosystems"`
	StateDiagram string          `json:"state_diagram"`
}

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, metaResponse{
		Name:         "WML Showcase",
		Tagline:      "建立在 WML Core 之上的可选集成工具包演示",
		Scenarios:    scenarios,
		States:       stateInfos(),
		StateGroups:  stateGroups(),
		Modules:      moduleDefs(),
		Ecosystems:   ecosystemMatrix(),
		StateDiagram: stateDiagramText,
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch, cancel := s.ctrl.Subscribe()
	defer cancel()

	send := func() bool {
		data, err := json.Marshal(s.ctrl.Snapshot())
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: state\ndata: %s\n\n", data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !send() {
		return
	}
	ping := time.NewTicker(20 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			if !send() {
				return
			}
		case <-ping.C:
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

type actionRequest struct {
	Action          string `json:"action"`
	Approve         *bool  `json:"approve,omitempty"`
	Scenario        string `json:"scenario,omitempty"`
	Enabled         *bool  `json:"enabled,omitempty"`
	IntervalSeconds *int   `json:"interval_seconds,omitempty"`
	StartupCheck    *bool  `json:"startup_check,omitempty"`
}

func (s *Server) handleAction(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 64<<10))
	dec.DisallowUnknownFields()
	var req actionRequest
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	if err := ensureEOF(dec); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}

	var err error
	switch req.Action {
	case "check":
		err = s.ctrl.StartCheck("manual")
	case "consent":
		if req.Approve == nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "consent requires approve")
			return
		}
		err = s.ctrl.Consent(*req.Approve)
	case "install_now":
		err = s.ctrl.ReadyInstallNow()
	case "wait_exit":
		err = s.ctrl.ReadyWaitExit()
	case "simulate_exit":
		err = s.ctrl.SimulateExit()
	case "cancel":
		err = s.ctrl.Cancel()
	case "reset":
		err = s.ctrl.Reset(req.Scenario)
	case "scheduler":
		if req.Enabled == nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "scheduler requires enabled")
			return
		}
		current := s.sched.View()
		interval := time.Duration(current.IntervalSeconds) * time.Second
		if req.IntervalSeconds != nil {
			if *req.IntervalSeconds < 1 || *req.IntervalSeconds > 86400 {
				writeError(w, http.StatusBadRequest, "invalid_request", "interval_seconds must be between 1 and 86400")
				return
			}
			interval = time.Duration(*req.IntervalSeconds) * time.Second
		}
		startup := current.StartupCheck
		if req.StartupCheck != nil {
			startup = *req.StartupCheck
		}
		err = s.sched.Configure(*req.Enabled, interval, startup)
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("unknown action %q", req.Action))
		return
	}
	if err != nil {
		if errors.Is(err, errConflict) {
			writeError(w, http.StatusConflict, "conflict", err.Error())
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.ctrl.Snapshot())
}

func ensureEOF(dec *json.Decoder) error {
	var extra any
	err := dec.Decode(&extra)
	if err == io.EOF {
		return nil
	}
	if err == nil {
		return errors.New("multiple JSON values in request body")
	}
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]string{"code": code, "message": message},
	})
}
