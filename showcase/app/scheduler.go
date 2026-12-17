package main

import (
	"fmt"
	"sync"
	"time"
)

// Scheduler implements the optional WML Kit scheduler module. It is disabled
// by default and only triggers a check when the controller is Idle.
type Scheduler struct {
	mu       sync.Mutex
	ctrl     *Controller
	channel  string
	enabled  bool
	interval time.Duration
	startup  bool
	next     time.Time
	stop     chan struct{}
	gen      int
	closed   bool
}

const (
	defaultSchedulerInterval = 30 * time.Second
	minSchedulerInterval     = time.Second
	maxSchedulerInterval     = 24 * time.Hour
)

func NewScheduler(ctrl *Controller, channel string) *Scheduler {
	return &Scheduler{ctrl: ctrl, channel: channel, interval: defaultSchedulerInterval}
}

// Configure applies the host's scheduler settings. The startup check runs
// only when explicitly enabled.
func (s *Scheduler) Configure(enabled bool, interval time.Duration, startup bool) error {
	if interval < minSchedulerInterval || interval > maxSchedulerInterval {
		return fmt.Errorf("interval must be between %s and %s", minSchedulerInterval, maxSchedulerInterval)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return conflictf("scheduler is closed")
	}
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
	}
	s.enabled = enabled
	s.interval = interval
	s.startup = startup
	s.next = time.Time{}
	s.gen++
	gen := s.gen
	var stop chan struct{}
	if enabled {
		s.next = time.Now().Add(interval)
		stop = make(chan struct{})
		s.stop = stop
		go s.loop(gen, interval, stop)
	}
	s.mu.Unlock()

	s.ctrl.Notify()
	if enabled && startup {
		_ = s.ctrl.StartCheck("startup")
	}
	return nil
}

func (s *Scheduler) loop(gen int, interval time.Duration, stop chan struct{}) {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-stop:
			return
		case <-timer.C:
			s.mu.Lock()
			if s.closed || !s.enabled || s.gen != gen {
				s.mu.Unlock()
				return
			}
			s.next = time.Now().Add(interval)
			s.mu.Unlock()
			_ = s.ctrl.StartCheck("scheduler")
			s.ctrl.Notify()
			timer.Reset(interval)
		}
	}
}

func (s *Scheduler) View() SchedulerView {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := SchedulerView{
		Enabled:         s.enabled,
		IntervalSeconds: int(s.interval / time.Second),
		StartupCheck:    s.startup,
		Channel:         s.channel,
	}
	if s.enabled && !s.next.IsZero() {
		v.NextCheck = s.next.UTC().Format(time.RFC3339)
	}
	return v
}

func (s *Scheduler) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.enabled = false
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
	}
}
