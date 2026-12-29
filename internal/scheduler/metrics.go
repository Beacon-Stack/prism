package scheduler

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// taskMetrics is what the scheduler tells about each job's runs. A nil
// *taskMetrics records nothing.
type taskMetrics struct {
	runs        *prometheus.CounterVec
	running     *prometheus.GaugeVec
	lastRun     *prometheus.GaugeVec
	lastSuccess *prometheus.GaugeVec
	lastTook    *prometheus.GaugeVec
}

// Instrument exposes every job's runs as prism_task_* metrics, labelled
// by job name. Call it once, after the jobs are added and before Start.
//
// The figures start with the process: a job that has not run since then
// has no last run, rather than one at time 0.
func (s *Scheduler) Instrument(reg prometheus.Registerer) {
	gauge := func(name, help string) *prometheus.GaugeVec {
		g := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: name, Help: help}, []string{"task"})
		reg.MustRegister(g)
		return g
	}
	m := &taskMetrics{
		runs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "prism_task_runs_total",
			Help: "Finished runs of a scheduled task, by outcome (ok, failed).",
		}, []string{"task", "outcome"}),
		running:     gauge("prism_task_running", "Runs of a scheduled task in progress."),
		lastRun:     gauge("prism_task_last_run_timestamp_seconds", "When a scheduled task last started, in Unix time. Absent until it runs."),
		lastSuccess: gauge("prism_task_last_success_timestamp_seconds", "When a scheduled task last finished without a failure, in Unix time. Absent until it does."),
		lastTook:    gauge("prism_task_last_duration_seconds", "How long a scheduled task's last finished run took. Absent until it runs."),
	}
	reg.MustRegister(m.runs)
	interval := gauge("prism_task_interval_seconds", "How often a scheduled task runs.")
	for _, j := range s.jobs {
		interval.WithLabelValues(j.Name).Set(j.Interval.Seconds())
		m.running.WithLabelValues(j.Name)
		m.runs.WithLabelValues(j.Name, "ok")
		m.runs.WithLabelValues(j.Name, "failed")
	}
	s.metrics = m
}

// started records the start of a run and returns what to call with its
// result.
func (m *taskMetrics) started(task string) func(error) {
	if m == nil {
		return func(error) {}
	}
	start := time.Now()
	m.running.WithLabelValues(task).Inc()
	m.lastRun.WithLabelValues(task).Set(float64(start.Unix()))
	return func(err error) {
		m.running.WithLabelValues(task).Dec()
		m.lastTook.WithLabelValues(task).Set(time.Since(start).Seconds())
		if err != nil {
			m.runs.WithLabelValues(task, "failed").Inc()
			return
		}
		m.runs.WithLabelValues(task, "ok").Inc()
		m.lastSuccess.WithLabelValues(task).Set(float64(time.Now().Unix()))
	}
}
