package redis

import "github.com/prometheus/client_golang/prometheus"

// Metrics are exported by Ledger on /metrics (LEDGER_METRICS_ADDR).
//
//	ledger_cache_operations_total{cache="report|budgets", op="get|set|invalidate", result="..."}
//	  get:        hit | miss | error | bypass | corrupt
//	  set:        ok | error | bypass
//	  invalidate: ok | error | bypass
//	ledger_cache_breaker_state   0 closed, 1 open, 2 half-open
//	ledger_cache_operation_duration_seconds{op}
type Metrics struct {
	ops      *prometheus.CounterVec
	breaker  prometheus.Gauge
	duration *prometheus.HistogramVec
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		ops: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ledger_cache_operations_total",
			Help: "Redis cache operations by cache, operation and result.",
		}, []string{"cache", "op", "result"}),
		breaker: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ledger_cache_breaker_state",
			Help: "Redis circuit breaker state: 0 closed, 1 open, 2 half-open.",
		}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "ledger_cache_operation_duration_seconds",
			Help:    "Duration of Redis calls that were actually sent.",
			Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25},
		}, []string{"op"}),
	}
	reg.MustRegister(m.ops, m.breaker, m.duration)
	return m
}

func (m *Metrics) inc(cache, op, result string) { m.ops.WithLabelValues(cache, op, result).Inc() }

// Labels used by the cache.
const (
	cacheReport  = "report"
	cacheBudgets = "budgets"

	opGet        = "get"
	opSet        = "set"
	opInvalidate = "invalidate"

	resHit     = "hit"
	resMiss    = "miss"
	resOK      = "ok"
	resError   = "error"
	resBypass  = "bypass"
	resCorrupt = "corrupt"
)
