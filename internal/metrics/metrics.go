// Package metrics は、Prometheus 形式のメトリクスを定義する。
package metrics

import (
	"math"
	"net/http"
	"strconv"

	dto "github.com/prometheus/client_model/go"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/Shineos/kekkai-ai/internal/engine/model"
)

// Metrics は、このプロセスのメトリクス一式。専用のレジストリに入れる（既定のレジストリは使わない）。
type Metrics struct {
	registry           *prometheus.Registry
	evaluateRequests   *prometheus.CounterVec
	evaluateDuration   *prometheus.HistogramVec
	evaluateStage      *prometheus.HistogramVec
	llmRequests        *prometheus.CounterVec
	llmDuration        *prometheus.HistogramVec
	findings           *prometheus.CounterVec
	reviews            *prometheus.CounterVec
	reviewsPending     prometheus.Gauge
	notify             *prometheus.CounterVec
	auditWriteFailures prometheus.Counter
	auditExport        *prometheus.CounterVec
	httpRequests       *prometheus.CounterVec
}

// New は、メトリクス一式を作る。
func New() *Metrics {
	reg := prometheus.NewRegistry()
	m := &Metrics{registry: reg}

	m.evaluateRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_evaluate_requests_total",
	}, []string{"decision", "phase"})
	m.evaluateDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kekkai_evaluate_duration_seconds",
		Buckets: []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5},
	}, []string{"phase"})
	m.evaluateStage = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kekkai_evaluate_stage_seconds",
		Buckets: []float64{0.0001, 0.00025, 0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1},
	}, []string{"stage"})
	m.llmRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_llm_requests_total",
	}, []string{"role", "result"})
	m.llmDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "kekkai_llm_duration_seconds",
		Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
	}, []string{"role"})
	m.findings = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_findings_total",
	}, []string{"rule", "decision"})
	m.reviews = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_reviews_total",
	}, []string{"status"})
	m.reviewsPending = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kekkai_reviews_pending",
	})
	m.notify = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_notify_total",
	}, []string{"result"})
	m.auditWriteFailures = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "kekkai_audit_write_failures_total",
	})
	// 監査イベントの外部への書き出しの結果（exported＝書き出せた件数、dropped＝書き出せず捨てた件数）。
	m.auditExport = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_audit_export_events_total",
	}, []string{"result"})
	m.httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kekkai_http_requests_total",
	}, []string{"route", "status"})
	reg.MustRegister(
		m.evaluateRequests, m.evaluateDuration, m.evaluateStage, m.llmRequests, m.llmDuration,
		m.findings, m.reviews, m.reviewsPending, m.notify, m.auditWriteFailures, m.auditExport, m.httpRequests,
	)
	return m
}

// Handler は、Prometheus 形式でメトリクスを返すハンドラー。
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{})
}

// ObserveEvaluation は、審査1回の結果を記録する。
func (m *Metrics) ObserveEvaluation(phase string, res *model.Result, seconds float64) {
	m.evaluateRequests.WithLabelValues(res.Decision().String(), phase).Inc()
	m.evaluateDuration.WithLabelValues(phase).Observe(seconds)
}

// LLMCall は、意味判定1回の結果を記録する（engine.Observer）。
func (m *Metrics) LLMCall(role, result string, seconds float64) {
	m.llmRequests.WithLabelValues(role, result).Inc()
	m.llmDuration.WithLabelValues(role).Observe(seconds)
}

// LLMUnavailable は、意味判定の失敗を記録する（engine.Observer）。
func (m *Metrics) LLMUnavailable(string) {}

// Finding は、判定の根拠になった検出結果を記録する（engine.Observer）。
func (m *Metrics) Finding(ruleID string, dec model.Decision) {
	m.findings.WithLabelValues(ruleID, dec.String()).Inc()
}

// Stage は、段階別の所要時間を記録する（engine.Observer）。
func (m *Metrics) Stage(stage string, seconds float64) {
	m.evaluateStage.WithLabelValues(stage).Observe(seconds)
}

// ReviewInc は、承認レコードがその状態になった件数を記録する。
func (m *Metrics) ReviewInc(status string) { m.reviews.WithLabelValues(status).Inc() }

// SetPending は、承認待ちの件数を記録する。
func (m *Metrics) SetPending(n int) { m.reviewsPending.Set(float64(n)) }

// NotifyInc は、通知の送信結果を記録する。
func (m *Metrics) NotifyInc(result string) { m.notify.WithLabelValues(result).Inc() }

// AuditWriteFailure は、監査ログの書き込みに失敗した回数を記録する。
func (m *Metrics) AuditWriteFailure() { m.auditWriteFailures.Inc() }

// AuditExportInc は、監査イベントの外部への書き出しの結果を記録する。
// result は exported（書き出せた）か dropped（書き出せず捨てた）で、n はその件数。
func (m *Metrics) AuditExportInc(result string, n int) {
	m.auditExport.WithLabelValues(result).Add(float64(n))
}

// HTTPInc は、HTTPリクエスト1件を記録する。route はハンドラーのパターン。
func (m *Metrics) HTTPInc(route string, status int) {
	m.httpRequests.WithLabelValues(route, strconv.Itoa(status)).Inc()
}

// Snapshot は、管理画面などに見せるための現在の集計を返す。
// 値はすべてこのプロセスが起動してからの累積（pending は現在値）。
type Snapshot struct {
	// Decisions は、判定（ALLOW、BLOCK、HUMAN_REVIEW）ごとの審査件数。
	Decisions map[string]float64
	// Evaluations は、審査の総件数。
	Evaluations float64
	// LatencyP50 と LatencyP99 は、審査1件の処理時間（秒）の概算分位点。
	// ヒストグラムのバケットから読む概算値であり、正確な分位点ではない。
	LatencyP50 float64
	LatencyP99 float64
	// Pending は、いま承認待ちの承認レコードの件数。
	Pending float64
	// ReviewsByStatus は、承認レコードがその状態になった累積件数（状態ごと）。
	ReviewsByStatus map[string]float64
	// Notifications は、Slack通知の結果（sent、failed など）ごとの件数。
	Notifications map[string]float64
	// AuditWriteFailures は、監査ログの書き込みに失敗した回数（0 が正常）。
	AuditWriteFailures float64
}

// Snapshot は、現在の集計を集めて返す。
func (m *Metrics) Snapshot() Snapshot {
	snap := Snapshot{
		Decisions:       map[string]float64{},
		ReviewsByStatus: map[string]float64{},
		Notifications:   map[string]float64{},
	}
	families, err := m.registry.Gather()
	if err != nil {
		return snap
	}
	for _, mf := range families {
		switch mf.GetName() {
		case "kekkai_evaluate_requests_total":
			for _, mc := range mf.GetMetric() {
				decision := labelOf(mc, "decision")
				v := mc.GetCounter().GetValue()
				snap.Decisions[decision] += v
				snap.Evaluations += v
			}
		case "kekkai_evaluate_duration_seconds":
			// 累積ヒストグラムをすべての phase で足し合わせて、概算の分位点を読む。
			var bounds []float64
			var counts []uint64
			var total uint64
			for i, mc := range mf.GetMetric() {
				total += mc.GetHistogram().GetSampleCount()
				for j, b := range mc.GetHistogram().GetBucket() {
					if i == 0 {
						bounds = append(bounds, b.GetUpperBound())
						counts = append(counts, 0)
					}
					counts[j] += b.GetCumulativeCount()
				}
			}
			snap.LatencyP50 = quantile(bounds, counts, total, 0.5)
			snap.LatencyP99 = quantile(bounds, counts, total, 0.99)
		case "kekkai_reviews_pending":
			for _, mc := range mf.GetMetric() {
				snap.Pending = mc.GetGauge().GetValue()
			}
		case "kekkai_reviews_total":
			for _, mc := range mf.GetMetric() {
				snap.ReviewsByStatus[labelOf(mc, "status")] += mc.GetCounter().GetValue()
			}
		case "kekkai_notify_total":
			for _, mc := range mf.GetMetric() {
				snap.Notifications[labelOf(mc, "result")] += mc.GetCounter().GetValue()
			}
		case "kekkai_audit_write_failures_total":
			for _, mc := range mf.GetMetric() {
				snap.AuditWriteFailures += mc.GetCounter().GetValue()
			}
		}
	}
	return snap
}

// quantile は、累積ヒストグラムのバケットから概算の分位点を返す。
// q の位置のバケット内で線形に補間する。total が 0 のときは 0 を返す。
// 最上位のバケット（+Inf）に落ちたときは、その手前の境界値で代用する（Infinity を返さないため）。
func quantile(bounds []float64, counts []uint64, total uint64, q float64) float64 {
	if total == 0 || len(bounds) == 0 {
		return 0
	}
	target := float64(total) * q
	var prevCount, prevBound float64
	for i, b := range bounds {
		c := float64(counts[i])
		if c >= target {
			if math.IsInf(b, 1) {
				return prevBound
			}
			// バケット内の割合で補間する（最初のバケットの下限は 0 とみなす）。
			frac := 0.0
			if d := c - prevCount; d > 0 {
				frac = (target - prevCount) / d
			}
			return prevBound + (b-prevBound)*frac
		}
		prevCount, prevBound = c, b
	}
	if last := bounds[len(bounds)-1]; !math.IsInf(last, 1) {
		return last
	}
	return 0
}

// labelOf は、メトリクスのラベルの値を返す（なければ空文字列）。
func labelOf(mc *dto.Metric, name string) string {
	for _, l := range mc.GetLabel() {
		if l.GetName() == name {
			return l.GetValue()
		}
	}
	return ""
}

// Registry は、本体が集計しているメトリクスのレジストリを返す。
// OpenTelemetry への書き出し（internal/otelx）が、このレジストリの値を OTLP の
// メトリクスとして橋渡しするときに使う。このレジストリ自体の読み書きはしない。
func (m *Metrics) Registry() *prometheus.Registry { return m.registry }
