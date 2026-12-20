package store

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

// LatencyPercentiles summarizes review latency in milliseconds across a window.
type LatencyPercentiles = gateway.LatencyPercentiles

// LatencyHistogramBucket is one display bucket for latency distribution charts.
type LatencyHistogramBucket = gateway.LatencyBucket

// RealtimeRPM summarizes rolling 1m / 5m / 15m and peak ingress rates.
type RealtimeRPM = gateway.RealtimeRPM

// RichAnalytics aliases gateway.Analytics with extended latency, folding, and RPM metrics populated.
type RichAnalytics = gateway.Analytics

func optionalTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

func (s *PG) increment(ctx context.Context, c gateway.Count) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := writeCount(ctx, tx, c); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func durationBand(ms int64) float64 {
	for _, upper := range []int64{1, 2, 5, 10, 20, 50, 100, 150, 200, 300, 500, 750, 1000, 1500, 2000, 3000, 5000, 7500, 10000, 15000, 30000, 60000, 120000, 300000} {
		if ms <= upper {
			return float64(upper)
		}
	}
	return math.Ceil(float64(ms)/300000) * 300000
}

func writeCount(ctx context.Context, tx pgx.Tx, c gateway.Count) error {
	a := newAggregate()
	a.add(c)
	return writeAggregate(ctx, tx, a, nil)
}

const endpointGroupSQL = `CASE WHEN protocol IN ('openai_images_generations','openai_images_edits') THEN 'openai_images' ELSE protocol END`
const analyticsWhere = ` bucket >= $1 AND bucket < $2
 AND protocol IN ('openai_chat','openai_responses','anthropic','openai_images_generations','openai_images_edits','openai_images','gemini')
 AND ($3='' OR ` + endpointGroupSQL + `=$3) AND ($4='' OR model=$4) `
const analyticsBucket = `CASE
 WHEN $5::bigint=86400 THEN date_trunc('day',bucket,$6::text)
 WHEN $5::bigint=3600 THEN date_trunc('hour',bucket,$6::text)
 ELSE date_bin(make_interval(secs => $5::double precision),bucket,'1970-01-01T00:00:00Z'::timestamptz)
 END`

// Analytics reads aggregate distributions in parallel, including clean requests,
// previous_total, folded_total, latency percentiles/histogram, and realtime RPM.
func (s *PG) Analytics(ctx context.Context, f gateway.AnalyticsFilter) (gateway.Analytics, error) {
	return s.analyticsCore(ctx, f, true)
}

// AnalyticsDetailed returns gateway.Analytics together with previous_total,
// folded_total, latency percentiles/histogram, and realtime RPM metrics.
func (s *PG) AnalyticsDetailed(ctx context.Context, f gateway.AnalyticsFilter) (RichAnalytics, error) {
	return s.analyticsCore(ctx, f, true)
}

func (s *PG) analyticsCore(ctx context.Context, f gateway.AnalyticsFilter, includeExtras bool) (RichAnalytics, error) {
	step := f.StepSeconds()
	out := gateway.Analytics{
		Since:            f.Since,
		Until:            f.Until,
		StepSeconds:      step,
		Traffic:          []gateway.TrafficPoint{},
		Previous:         []gateway.TrafficPoint{},
		Distributions:    []gateway.DistributionPoint{},
		Scenes:           []gateway.ScenePoint{},
		Errors:           []gateway.ErrorPoint{},
		Models:           []string{},
		LatencyHistogram: []LatencyHistogramBucket{},
	}
	zone := f.Timezone
	if zone == "" {
		zone = "UTC"
	}

	queryTraffic := func(qctx context.Context, since, until time.Time) ([]gateway.TrafficPoint, error) {
		rows, err := s.pool.Query(qctx, `SELECT `+analyticsBucket+`,`+endpointGroupSQL+`,model,outcome,sum(count),sum(classifier_samples),sum(classifier_sum_ms) FROM gateway_counts_minute WHERE `+analyticsWhere+` GROUP BY 1,2,3,4 ORDER BY 1`, since, until, f.Endpoint, f.Model, step, zone)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		points := []gateway.TrafficPoint{}
		for rows.Next() {
			var p gateway.TrafficPoint
			if err := rows.Scan(&p.Time, &p.Endpoint, &p.Model, &p.Outcome, &p.Count, &p.ClassifierCalls, &p.ClassifierSumMS); err != nil {
				return nil, err
			}
			points = append(points, p)
		}
		return points, rows.Err()
	}

	g, gctx := errgroup.WithContext(ctx)
	var (
		traffic       []gateway.TrafficPoint
		previous      []gateway.TrafficPoint
		distributions []gateway.DistributionPoint
		scenes        []gateway.ScenePoint
		errPoints     []gateway.ErrorPoint
		models        []string
		foldedEvents  int64
		realtime      RealtimeRPM
	)

	g.Go(func() error {
		var err error
		traffic, err = queryTraffic(gctx, f.Since, f.Until)
		return err
	})

	g.Go(func() error {
		var err error
		prevSince := f.Since.Add(-f.Until.Sub(f.Since))
		previous, err = queryTraffic(gctx, prevSince, f.Since)
		return err
	})

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT `+analyticsBucket+`,`+endpointGroupSQL+`,model,metric,upper_bound,sum(count) FROM gateway_measurements_minute WHERE `+analyticsWhere+` GROUP BY 1,2,3,4,5 ORDER BY 1,4,5`, f.Since, f.Until, f.Endpoint, f.Model, step, zone)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []gateway.DistributionPoint{}
		for rows.Next() {
			var p gateway.DistributionPoint
			if err := rows.Scan(&p.Time, &p.Endpoint, &p.Model, &p.Metric, &p.Upper, &p.Count); err != nil {
				return err
			}
			list = append(list, p)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		distributions = list
		return nil
	})

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT `+analyticsBucket+`,`+endpointGroupSQL+`,scene_id,max(scene_name),action,winner_id,max(winner_name),sum(count) FROM gateway_scene_matches_minute WHERE `+analyticsWhere+` GROUP BY 1,2,3,5,6 ORDER BY 1`, f.Since, f.Until, f.Endpoint, f.Model, step, zone)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []gateway.ScenePoint{}
		for rows.Next() {
			var p gateway.ScenePoint
			if err := rows.Scan(&p.Time, &p.Endpoint, &p.SceneID, &p.Name, &p.Action, &p.WinnerID, &p.WinnerName, &p.Count); err != nil {
				return err
			}
			list = append(list, p)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		scenes = list
		return nil
	})

	g.Go(func() error {
		rows, err := s.pool.Query(gctx, `SELECT `+analyticsBucket+`,`+endpointGroupSQL+`,kind,sum(count) FROM gateway_jev_errors_minute WHERE `+analyticsWhere+` AND kind NOT IN ('classifier_input_too_long','session_blocked') GROUP BY 1,2,3 ORDER BY 1`, f.Since, f.Until, f.Endpoint, f.Model, step, zone)
		if err != nil {
			return err
		}
		defer rows.Close()
		list := []gateway.ErrorPoint{}
		for rows.Next() {
			var p gateway.ErrorPoint
			if err := rows.Scan(&p.Time, &p.Endpoint, &p.Kind, &p.Count); err != nil {
				return err
			}
			list = append(list, p)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		errPoints = list
		return nil
	})

	// Avoid a duplicate scan of gateway_counts_minute when f.Model is empty:
	// all models in [Since, Until] for f.Endpoint are already present in traffic.
	if f.Model != "" {
		g.Go(func() error {
			rows, err := s.pool.Query(gctx, `SELECT DISTINCT model FROM gateway_counts_minute WHERE bucket >= $1 AND bucket < $2 AND ($3='' OR `+endpointGroupSQL+`=$3) AND model<>'' AND protocol IN ('openai_chat','openai_responses','anthropic','openai_images_generations','openai_images_edits','openai_images','gemini') ORDER BY model`, f.Since, f.Until, f.Endpoint)
			if err != nil {
				return err
			}
			defer rows.Close()
			list := []string{}
			for rows.Next() {
				var model string
				if err := rows.Scan(&model); err != nil {
					return err
				}
				list = append(list, model)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			models = list
			return nil
		})
	}

	if includeExtras {
		g.Go(func() error {
			err := s.pool.QueryRow(gctx, `SELECT count(*) FROM audit_events
				WHERE time >= $1 AND time < $2 AND risk_text_folded = true
				AND ($3='' OR risk_protocol=$3 OR ($3='openai_images' AND risk_protocol IN ('openai_images_generations','openai_images_edits')))
				AND ($4='' OR risk_model=$4)`, f.Since, f.Until, f.Endpoint, f.Model).Scan(&foldedEvents)
			return err
		})
		g.Go(func() error {
			var err error
			realtime, err = s.RealtimeRPM(gctx, f.Endpoint, f.Model)
			return err
		})
	}

	if err := g.Wait(); err != nil {
		return out, err
	}

	out.Traffic = traffic
	out.Previous = previous
	out.Distributions = distributions
	out.Scenes = scenes
	out.Errors = errPoints
	if f.Model != "" {
		out.Models = models
	} else {
		out.Models = distinctModelsFromTraffic(traffic)
	}

	if includeExtras {
		var prevTotal int64
		for _, p := range previous {
			prevTotal += p.Count
		}
		out.PreviousTotal = prevTotal

		var foldedMeasured int64
		for _, d := range distributions {
			if d.Metric == "folded" {
				foldedMeasured += d.Count
			}
		}
		if foldedMeasured > foldedEvents {
			out.FoldedTotal = foldedMeasured
		} else {
			out.FoldedTotal = foldedEvents
		}

		pcts, hist := computeLatencySummary(distributions, traffic)
		out.LatencyPercentiles = &pcts
		out.LatencyHistogram = hist
		rtCopy := realtime
		out.Realtime = &rtCopy
	}
	return out, nil
}

func distinctModelsFromTraffic(points []gateway.TrafficPoint) []string {
	if len(points) == 0 {
		return []string{}
	}
	seen := make(map[string]struct{}, 16)
	out := make([]string, 0, 16)
	for _, p := range points {
		if p.Model == "" {
			continue
		}
		if _, ok := seen[p.Model]; ok {
			continue
		}
		seen[p.Model] = struct{}{}
		out = append(out, p.Model)
	}
	slices.Sort(out)
	return out
}

func computeLatencySummary(distributions []gateway.DistributionPoint, traffic []gateway.TrafficPoint) (LatencyPercentiles, []LatencyHistogramBucket) {
	byUpper := map[float64]int64{}
	var totalCount int64
	var maxUpper float64
	for _, d := range distributions {
		if d.Metric != "review_ms" || d.Count <= 0 {
			continue
		}
		byUpper[d.Upper] += d.Count
		totalCount += d.Count
		if d.Upper > maxUpper {
			maxUpper = d.Upper
		}
	}

	uppers := make([]float64, 0, len(byUpper))
	for u := range byUpper {
		uppers = append(uppers, u)
	}
	slices.Sort(uppers)

	quantile := func(pct float64) int64 {
		if totalCount == 0 {
			return 0
		}
		target := int64(math.Ceil(float64(totalCount) * pct / 100.0))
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
		return int64(math.Round(maxUpper))
	}

	var calls, sumMS int64
	for _, p := range traffic {
		calls += p.ClassifierCalls
		sumMS += p.ClassifierSumMS
	}
	var avg int64
	if calls > 0 {
		avg = sumMS / calls
	} else if totalCount > 0 {
		var weighted float64
		for _, u := range uppers {
			weighted += u * float64(byUpper[u])
		}
		avg = int64(math.Round(weighted / float64(totalCount)))
	}

	pcts := LatencyPercentiles{
		P50: quantile(50),
		P95: quantile(95),
		P99: quantile(99),
		Avg: avg,
		Max: int64(math.Round(maxUpper)),
	}

	type bandDef struct {
		label string
		maxMS float64
	}
	bands := []bandDef{
		{label: "<=50ms", maxMS: 50},
		{label: "50-100ms", maxMS: 100},
		{label: "100-200ms", maxMS: 200},
		{label: "200-500ms", maxMS: 500},
		{label: "500ms-1s", maxMS: 1000},
		{label: "1-2s", maxMS: 2000},
		{label: "2-5s", maxMS: 5000},
		{label: ">5s", maxMS: math.Inf(1)},
	}
	hist := make([]LatencyHistogramBucket, len(bands))
	for i, b := range bands {
		hist[i] = LatencyHistogramBucket{Bucket: b.label}
	}
	for u, n := range byUpper {
		for i, b := range bands {
			if u <= b.maxMS {
				hist[i].Count += n
				break
			}
		}
	}
	return pcts, hist
}

// ObservedModels returns distinct non-empty models seen over the last 30 days.
func (s *PG) ObservedModels(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT model FROM gateway_counts_minute
		WHERE bucket >= now() - interval '30 days' AND model <> ''
		ORDER BY model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// RealtimeRPM computes 1m, 5m, 15m average RPM and 15m peak minute RPM from PG minute aggregates.
func (s *PG) RealtimeRPM(ctx context.Context, endpoint, model string) (RealtimeRPM, error) {
	now := time.Now().UTC().Truncate(time.Minute)
	since := now.Add(-15 * time.Minute)
	rows, err := s.pool.Query(ctx, `SELECT bucket, sum(count) FROM gateway_counts_minute
		WHERE bucket >= $1 AND bucket <= $2
		AND protocol IN ('openai_chat','openai_responses','anthropic','openai_images_generations','openai_images_edits','openai_images','gemini')
		AND ($3='' OR `+endpointGroupSQL+`=$3)
		AND ($4='' OR model=$4)
		GROUP BY bucket ORDER BY bucket`, since, now, endpoint, model)
	if err != nil {
		return RealtimeRPM{}, err
	}
	defer rows.Close()

	var sum1m, sum5m, sum15m, peak int64
	cutoff1m := now.Add(-1 * time.Minute)
	cutoff5m := now.Add(-5 * time.Minute)
	for rows.Next() {
		var bucket time.Time
		var n int64
		if err := rows.Scan(&bucket, &n); err != nil {
			return RealtimeRPM{}, err
		}
		sum15m += n
		if n > peak {
			peak = n
		}
		if !bucket.Before(cutoff5m) {
			sum5m += n
		}
		if !bucket.Before(cutoff1m) {
			sum1m += n
		}
	}
	if err := rows.Err(); err != nil {
		return RealtimeRPM{}, err
	}
	return RealtimeRPM{
		RPM1m:   float64(sum1m),
		RPM5m:   math.Round(float64(sum5m)/5.0*10) / 10,
		RPM15m:  math.Round(float64(sum15m)/15.0*10) / 10,
		PeakRPM: float64(peak),
	}, nil
}
