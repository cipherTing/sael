package gateway

import (
	"math"
	"slices"
	"time"
	_ "time/tzdata" // The minimal Docker image has no system time zone database.
)

// SceneMatch identifies a matching scene and the scene that won priority.
type SceneMatch struct {
	SceneID    string `json:"scene_id"`
	Name       string `json:"name"`
	Action     string `json:"action"`
	WinnerID   string `json:"winner_id"`
	WinnerName string `json:"winner_name"`
}

// AnalyticsFilter applies the same time and request dimensions to all analytics.
type AnalyticsFilter struct {
	Since, Until          time.Time
	Endpoint, Model       string
	Granularity, Timezone string
}

// StepSeconds returns the selected bucket width in seconds.
func (f AnalyticsFilter) StepSeconds() int64 {
	if seconds := map[string]int64{"1m": 60, "5m": 300, "1h": 3600, "1d": 86400}[f.Granularity]; seconds != 0 {
		return seconds
	}
	return 3600
}

// TrafficPoint contains aggregate request outcomes for a time bucket.
type TrafficPoint struct {
	ClassifierCalls int64     `json:"classifier_calls"`
	ClassifierSumMS int64     `json:"classifier_sum_ms"`
	Time            time.Time `json:"time"`
	Endpoint        string    `json:"endpoint"`
	Model           string    `json:"model"`
	Outcome         string    `json:"outcome"`
	Count           int64     `json:"count"`
}

// DistributionPoint contains one non-cumulative histogram bucket.
type DistributionPoint struct {
	Time     time.Time `json:"time"`
	Endpoint string    `json:"endpoint"`
	Model    string    `json:"model"`
	Metric   string    `json:"metric"`
	Upper    float64   `json:"upper"`
	Count    int64     `json:"count"`
}

// ScenePoint counts a scene match at its request time.
type ScenePoint struct {
	Time     time.Time `json:"time"`
	Endpoint string    `json:"endpoint"`
	SceneMatch
	Count int64 `json:"count"`
}

// ErrorPoint counts a Jev failure category.
type ErrorPoint struct {
	Time     time.Time `json:"time"`
	Endpoint string    `json:"endpoint"`
	Kind     string    `json:"kind"`
	Count    int64     `json:"count"`
}

// LatencyPercentiles summarizes classifier latency statistics over the selected window.
type LatencyPercentiles struct {
	P50 int64 `json:"p50"`
	P95 int64 `json:"p95"`
	P99 int64 `json:"p99"`
	Avg int64 `json:"avg"`
	Max int64 `json:"max"`
}

// LatencyBucket aggregates classifier latency samples into one display bucket.
type LatencyBucket struct {
	Bucket string `json:"bucket"`
	Count  int64  `json:"count"`
}

// RealtimeRPM reports short-window rolling and peak ingress request rates.
type RealtimeRPM struct {
	RPM1m   float64 `json:"rpm_1m"`
	RPM5m   float64 `json:"rpm_5m"`
	RPM15m  float64 `json:"rpm_15m"`
	PeakRPM float64 `json:"peak_rpm"`
}

// Analytics combines traffic and distributions without requiring normal request logs.
type Analytics struct {
	CurrentRPM         *int64              `json:"current_rpm,omitempty"`
	StepSeconds        int64               `json:"step_seconds"`
	Since              time.Time           `json:"since"`
	Until              time.Time           `json:"until"`
	Traffic            []TrafficPoint      `json:"traffic"`
	Previous           []TrafficPoint      `json:"previous"`
	Distributions      []DistributionPoint `json:"distributions"`
	Scenes             []ScenePoint        `json:"scenes"`
	Errors             []ErrorPoint        `json:"errors"`
	Models             []string            `json:"models"`
	FoldedTotal        int64               `json:"folded_total"`
	PreviousTotal      int64               `json:"previous_total"`
	LatencyPercentiles *LatencyPercentiles `json:"latency_percentiles"`
	LatencyHistogram   []LatencyBucket     `json:"latency_histogram"`
	Realtime           *RealtimeRPM        `json:"realtime"`
}

var latencyDisplayBands = []struct {
	label string
	upper float64
}{
	{"<=50ms", 50},
	{"50-100ms", 100},
	{"100-200ms", 200},
	{"200-500ms", 500},
	{"500ms-1s", 1000},
	{"1-2s", 2000},
	{"2-5s", 5000},
	{">5s", math.Inf(1)},
}

// enrichAnalytics ensures extended analytics summaries are always populated
// consistently even when backed by minimal or in-memory store doubles.
func enrichAnalytics(a *Analytics) {
	if a == nil {
		return
	}
	if a.Traffic == nil {
		a.Traffic = []TrafficPoint{}
	}
	if a.Previous == nil {
		a.Previous = []TrafficPoint{}
	}
	if a.Distributions == nil {
		a.Distributions = []DistributionPoint{}
	}
	if a.Scenes == nil {
		a.Scenes = []ScenePoint{}
	}
	if a.Errors == nil {
		a.Errors = []ErrorPoint{}
	}
	if a.Models == nil {
		a.Models = []string{}
	}
	if a.PreviousTotal == 0 && len(a.Previous) > 0 {
		var prev int64
		for _, p := range a.Previous {
			prev += p.Count
		}
		a.PreviousTotal = prev
	}
	if a.FoldedTotal == 0 {
		for _, p := range a.Traffic {
			if p.Outcome == "folded" {
				a.FoldedTotal += p.Count
			}
		}
		if a.FoldedTotal == 0 {
			for _, d := range a.Distributions {
				if d.Metric == "folded" {
					a.FoldedTotal += d.Count
				}
			}
		}
	}
	if a.LatencyPercentiles == nil || len(a.LatencyHistogram) == 0 {
		pct, hist := computeLatencyStats(a.Distributions, a.Traffic)
		if a.LatencyPercentiles == nil {
			a.LatencyPercentiles = &pct
		}
		if len(a.LatencyHistogram) == 0 {
			a.LatencyHistogram = hist
		}
	}
	if a.Realtime == nil {
		rt := computeRealtimeFallback(a)
		a.Realtime = &rt
	}
}

func computeLatencyStats(distributions []DistributionPoint, traffic []TrafficPoint) (LatencyPercentiles, []LatencyBucket) {
	byUpper := make(map[float64]int64)
	var totalSamples int64
	var weightedSum float64
	bandCounts := make([]int64, len(latencyDisplayBands))
	for _, d := range distributions {
		if (d.Metric != "review_ms" && d.Metric != "classifier_ms") || d.Count <= 0 {
			continue
		}
		byUpper[d.Upper] += d.Count
		totalSamples += d.Count
		weightedSum += d.Upper * float64(d.Count)
		for i, band := range latencyDisplayBands {
			if d.Upper <= band.upper {
				bandCounts[i] += d.Count
				break
			}
		}
	}
	hist := make([]LatencyBucket, len(latencyDisplayBands))
	for i, band := range latencyDisplayBands {
		hist[i] = LatencyBucket{Bucket: band.label, Count: bandCounts[i]}
	}
	var calls, sumMS int64
	for _, p := range traffic {
		calls += p.ClassifierCalls
		sumMS += p.ClassifierSumMS
	}
	var pct LatencyPercentiles
	if calls > 0 {
		pct.Avg = sumMS / calls
	} else if totalSamples > 0 {
		pct.Avg = int64(math.Round(weightedSum / float64(totalSamples)))
	}
	if totalSamples == 0 {
		return pct, hist
	}
	uppers := make([]float64, 0, len(byUpper))
	for u := range byUpper {
		uppers = append(uppers, u)
	}
	slices.Sort(uppers)
	pct.Max = int64(math.Round(uppers[len(uppers)-1]))
	quantile := func(p int64) int64 {
		target := (totalSamples*p + 99) / 100
		if target < 1 {
			target = 1
		}
		var seen int64
		for _, u := range uppers {
			seen += byUpper[u]
			if seen >= target {
				return int64(math.Round(u))
			}
		}
		return pct.Max
	}
	pct.P50 = quantile(50)
	pct.P95 = quantile(95)
	pct.P99 = quantile(99)
	return pct, hist
}

func computeRealtimeFallback(a *Analytics) RealtimeRPM {
	var rt RealtimeRPM
	if a.CurrentRPM != nil && *a.CurrentRPM > 0 {
		rt.RPM1m = float64(*a.CurrentRPM)
	}
	if len(a.Traffic) == 0 {
		rt.PeakRPM = rt.RPM1m
		return rt
	}
	stepMinutes := a.StepSeconds / 60
	if stepMinutes < 1 {
		stepMinutes = 1
	}
	perBucket := make(map[int64]int64)
	anchor := a.Until
	if anchor.IsZero() {
		anchor = time.Now().UTC()
	}
	var sum5m, sum15m int64
	for _, p := range a.Traffic {
		ts := p.Time.Unix()
		perBucket[ts] += p.Count
		age := anchor.Sub(p.Time)
		if age >= 0 && age <= 5*time.Minute {
			sum5m += p.Count
		}
		if age >= 0 && age <= 15*time.Minute {
			sum15m += p.Count
		}
	}
	var peak float64
	for _, n := range perBucket {
		rpm := math.Round(float64(n)/float64(stepMinutes)*10) / 10
		if rpm > peak {
			peak = rpm
		}
	}
	if rt.RPM1m > peak {
		peak = rt.RPM1m
	}
	rt.RPM5m = math.Round(float64(sum5m)/5.0*10) / 10
	rt.RPM15m = math.Round(float64(sum15m)/15.0*10) / 10
	rt.PeakRPM = peak
	return rt
}
