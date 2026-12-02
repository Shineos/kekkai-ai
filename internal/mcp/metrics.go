package mcp

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Metrics は、ゲートウェイのメトリクス一式。専用レジストリに入れる（既定のレジストリは使わない）。
type Metrics struct {
	registry *prometheus.Registry
	calls    *prometheus.CounterVec
	hold     prometheus.Histogram
}

// NewMetrics は、メトリクス一式を作る。
func NewMetrics() *Metrics {
	m := &Metrics{registry: prometheus.NewRegistry()}
	m.calls = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_mcp_calls_total",
	}, []string{"result"})
	m.hold = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "kekkai_mcp_hold_seconds",
		Buckets: []float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30, 60},
	})
	m.registry.MustRegister(m.calls, m.hold)
	return m
}

// CallsInc は、tools/call の結果を数える。result は allowed / blocked / held /
// hold_timeout / cancelled / unreachable / error。
func (m *Metrics) CallsInc(result string) {
	if m != nil {
		m.calls.WithLabelValues(result).Inc()
	}
}

// HoldObserve は、HUMAN_REVIEW の保留時間を記録する。
func (m *Metrics) HoldObserve(seconds float64) {
	if m != nil {
		m.hold.Observe(seconds)
	}
}

// Handler は、Prometheus 形式の HTTP ハンドラ。
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}
