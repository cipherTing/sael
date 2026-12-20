package store

import (
	"context"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cipherTing/sael/gateway/internal/gateway"
)

type aggregateKey struct {
	Kind      string    `json:"kind"`
	Bucket    time.Time `json:"bucket"`
	Protocol  string    `json:"protocol"`
	Model     string    `json:"model"`
	Outcome   string    `json:"outcome"`
	Metric    string    `json:"metric"`
	Upper     float64   `json:"upper_bound"`
	SceneID   string    `json:"scene_id"`
	Action    string    `json:"action"`
	WinnerID  string    `json:"winner_id"`
	ErrorKind string    `json:"error_kind"`
}

type aggregateRow struct {
	aggregateKey
	Count      int64     `json:"count"`
	SumMS      int64     `json:"sum_ms"`
	Samples    int64     `json:"samples"`
	LastSeen   time.Time `json:"last_seen"`
	Name       string    `json:"scene_name"`
	WinnerName string    `json:"winner_name"`
}

type aggregate map[aggregateKey]aggregateRow

func newAggregate() aggregate { return make(aggregate) }

func (a aggregate) merge(r aggregateRow) {
	for _, value := range []*string{&r.Kind, &r.Protocol, &r.Model, &r.Outcome, &r.Metric, &r.SceneID, &r.Action, &r.WinnerID, &r.ErrorKind, &r.Name, &r.WinnerName} {
		*value = postgresText(*value)
	}
	old := a[r.aggregateKey]
	r.Count += old.Count
	r.SumMS += old.SumMS
	r.Samples += old.Samples
	if old.LastSeen.After(r.LastSeen) {
		r.LastSeen = old.LastSeen
	}
	a[r.aggregateKey] = r
}

func (a aggregate) add(c gateway.Count) {
	key := aggregateKey{Kind: "count", Bucket: c.Time.UTC().Truncate(time.Minute), Protocol: c.Protocol, Model: c.Model, Outcome: c.Outcome}
	row := aggregateRow{aggregateKey: key, Count: 1, LastSeen: c.Time}
	if c.ClassifierSample {
		row.Samples = 1
		row.SumMS = c.ClassifierMS
	}
	a.merge(row)
	key.Outcome = ""
	measurement := func(metric string, upper float64) {
		k := key
		k.Kind = "measure"
		k.Metric = metric
		k.Upper = upper
		a.merge(aggregateRow{aggregateKey: k, Count: 1})
	}
	if c.CacheLookup {
		measurement("cache_lookup", 0)
	}
	if c.CacheHit {
		measurement("cache_hit", 0)
	}
	if c.Folded {
		measurement("folded", 0)
	}
	if c.ClassifierSample {
		measurement("review_ms", durationBand(c.ClassifierMS))
	}
	if c.Outcome == "blocked" || c.Outcome == "hit_allowed" {
		for _, s := range c.Scores {
			step := .05
			if s.Type == "score" {
				step = .1
			}
			measurement("hit_score:"+s.Question, math.Round(math.Max(step, math.Ceil(s.Value/step-1e-9)*step)*100)/100)
		}
		for _, s := range c.SceneMatches {
			k := key
			k.Kind = "scene"
			k.SceneID = s.SceneID
			k.Action = s.Action
			k.WinnerID = s.WinnerID
			a.merge(aggregateRow{aggregateKey: k, Count: 1, Name: s.Name, WinnerName: s.WinnerName})
		}
	}
	if c.Outcome == "unreviewed" && c.ErrorKind != "" {
		k := key
		k.Kind = "error"
		k.ErrorKind = c.ErrorKind
		a.merge(aggregateRow{aggregateKey: k, Count: 1})
	}
}

func (a aggregate) rows() []aggregateRow {
	out := make([]aggregateRow, 0, len(a))
	for _, r := range a {
		out = append(out, r)
	}
	return out
}

const (
	insertCountsSQL = `INSERT INTO gateway_counts_minute(bucket,protocol,model,outcome,count,classifier_sum_ms,classifier_samples,last_seen)
 SELECT bucket,protocol,model,outcome,count,sum_ms,samples,last_seen
 FROM jsonb_to_recordset($1::jsonb) AS x(bucket timestamptz,protocol text,model text,outcome text,count bigint,sum_ms bigint,samples bigint,last_seen timestamptz)
 ON CONFLICT(bucket,protocol,model,outcome) DO UPDATE SET count=gateway_counts_minute.count+EXCLUDED.count,classifier_sum_ms=gateway_counts_minute.classifier_sum_ms+EXCLUDED.classifier_sum_ms,classifier_samples=gateway_counts_minute.classifier_samples+EXCLUDED.classifier_samples,last_seen=GREATEST(gateway_counts_minute.last_seen,EXCLUDED.last_seen)`

	insertMeasuresSQL = `INSERT INTO gateway_measurements_minute(bucket,protocol,model,metric,upper_bound,count)
 SELECT bucket,protocol,model,metric,upper_bound,count
 FROM jsonb_to_recordset($1::jsonb) AS x(bucket timestamptz,protocol text,model text,metric text,upper_bound double precision,count bigint)
 ON CONFLICT(bucket,protocol,model,metric,upper_bound) DO UPDATE SET count=gateway_measurements_minute.count+EXCLUDED.count`

	insertScenesSQL = `INSERT INTO gateway_scene_matches_minute(bucket,protocol,model,scene_id,scene_name,action,winner_id,winner_name,count)
 SELECT bucket,protocol,model,scene_id,scene_name,action,winner_id,winner_name,count
 FROM jsonb_to_recordset($1::jsonb) AS x(bucket timestamptz,protocol text,model text,scene_id text,scene_name text,action text,winner_id text,winner_name text,count bigint)
 ON CONFLICT(bucket,protocol,model,scene_id,action,winner_id) DO UPDATE SET count=gateway_scene_matches_minute.count+EXCLUDED.count,scene_name=EXCLUDED.scene_name,winner_name=EXCLUDED.winner_name`

	insertErrorsSQL = `INSERT INTO gateway_jev_errors_minute(bucket,protocol,model,kind,count)
 SELECT bucket,protocol,model,error_kind,count
 FROM jsonb_to_recordset($1::jsonb) AS x(bucket timestamptz,protocol text,model text,error_kind text,count bigint)
 ON CONFLICT(bucket,protocol,model,kind) DO UPDATE SET count=gateway_jev_errors_minute.count+EXCLUDED.count`
)

type reviewSecondRow struct {
	Second time.Time `json:"second"`
	Count  int64     `json:"count"`
}

type reviewCountKey struct {
	Bucket  time.Time
	KeyID   string
	Outcome string
}

type reviewCountRow struct {
	Bucket          time.Time `json:"bucket"`
	KeyID           string    `json:"key_id"`
	Outcome         string    `json:"outcome"`
	Count           int64     `json:"count"`
	DurationSumMS   int64     `json:"duration_sum_ms"`
	DurationSamples int64     `json:"duration_samples"`
	CacheHits       int64     `json:"cache_hits"`
}

type reviewSceneKey struct {
	Bucket  time.Time
	KeyID   string
	SceneID string
}

type reviewSceneRow struct {
	Bucket    time.Time `json:"bucket"`
	KeyID     string    `json:"key_id"`
	SceneID   string    `json:"scene_id"`
	SceneName string    `json:"scene_name"`
	Count     int64     `json:"count"`
}

type reviewLatencyKey struct {
	Bucket  time.Time
	UpperMS int64
}

type reviewLatencyRow struct {
	Bucket  time.Time `json:"bucket"`
	UpperMS int64     `json:"upper_ms"`
	Count   int64     `json:"count"`
}

type reviewStatAggregate struct {
	seconds   []reviewSecondRow
	counts    []reviewCountRow
	scenes    []reviewSceneRow
	latencies []reviewLatencyRow
}

// aggregateReviewStats collapses N per-request ReviewAPIStat rows in memory so
// PostgreSQL executes at most 4 set-based upserts per batch regardless of batch size.
func aggregateReviewStats(stats []gateway.ReviewAPIStat) reviewStatAggregate {
	if len(stats) == 0 {
		return reviewStatAggregate{}
	}
	secMap := make(map[time.Time]int64, len(stats))
	countMap := make(map[reviewCountKey]*reviewCountRow, len(stats))
	sceneMap := make(map[reviewSceneKey]*reviewSceneRow)
	latMap := make(map[reviewLatencyKey]int64, len(stats))

	for _, stat := range stats {
		sec := stat.Time.UTC().Truncate(time.Second)
		secMap[sec]++

		bucket := stat.Time.UTC().Truncate(time.Minute)
		keyID := postgresText(stat.APIKeyID)
		outcome := postgresText(stat.Outcome)
		ck := reviewCountKey{Bucket: bucket, KeyID: keyID, Outcome: outcome}
		cr := countMap[ck]
		if cr == nil {
			cr = &reviewCountRow{Bucket: bucket, KeyID: keyID, Outcome: outcome}
			countMap[ck] = cr
		}
		cr.Count++
		cr.DurationSumMS += stat.DurationMS
		cr.DurationSamples++
		cr.CacheHits += boolInt(stat.CacheHit)

		scenes := stat.Scenes
		if len(scenes) == 0 && stat.SceneID != "" {
			scenes = []gateway.ReviewAPIScene{{ID: stat.SceneID, Name: stat.SceneName}}
		}
		for _, scene := range scenes {
			sceneID := postgresText(scene.ID)
			sk := reviewSceneKey{Bucket: bucket, KeyID: keyID, SceneID: sceneID}
			sr := sceneMap[sk]
			if sr == nil {
				sr = &reviewSceneRow{Bucket: bucket, KeyID: keyID, SceneID: sceneID}
				sceneMap[sk] = sr
			}
			sr.SceneName = postgresText(scene.Name)
			sr.Count++
		}

		latMap[reviewLatencyKey{Bucket: bucket, UpperMS: reviewAPIUpperMS(stat.DurationMS)}]++
	}

	out := reviewStatAggregate{
		seconds:   make([]reviewSecondRow, 0, len(secMap)),
		counts:    make([]reviewCountRow, 0, len(countMap)),
		scenes:    make([]reviewSceneRow, 0, len(sceneMap)),
		latencies: make([]reviewLatencyRow, 0, len(latMap)),
	}
	for sec, n := range secMap {
		out.seconds = append(out.seconds, reviewSecondRow{Second: sec, Count: n})
	}
	for _, r := range countMap {
		out.counts = append(out.counts, *r)
	}
	for _, r := range sceneMap {
		out.scenes = append(out.scenes, *r)
	}
	for k, n := range latMap {
		out.latencies = append(out.latencies, reviewLatencyRow{Bucket: k.Bucket, UpperMS: k.UpperMS, Count: n})
	}
	return out
}

func writeAggregate(ctx context.Context, tx pgx.Tx, a aggregate, events []gateway.Event, reviewStats ...[]gateway.ReviewAPIStat) error {
	batch := &pgx.Batch{}
	if len(a) > 0 {
		var counts, measures, scenes, errs []aggregateRow
		for _, r := range a {
			switch r.Kind {
			case "count":
				counts = append(counts, r)
			case "measure":
				// Drop legacy dead jev_ms rows if replayed from an older stream entry.
				if r.Metric == "jev_ms" {
					continue
				}
				measures = append(measures, r)
			case "scene":
				scenes = append(scenes, r)
			case "error":
				errs = append(errs, r)
			}
		}
		queueRows := func(sql string, rows []aggregateRow) error {
			if len(rows) == 0 {
				return nil
			}
			raw, err := marshalPostgresJSON(rows)
			if err != nil {
				return err
			}
			batch.Queue(sql, raw)
			return nil
		}
		if err := queueRows(insertCountsSQL, counts); err != nil {
			return err
		}
		if err := queueRows(insertMeasuresSQL, measures); err != nil {
			return err
		}
		if err := queueRows(insertScenesSQL, scenes); err != nil {
			return err
		}
		if err := queueRows(insertErrorsSQL, errs); err != nil {
			return err
		}
	}
	if len(events) > 0 {
		raw, err := marshalPostgresJSON(events)
		if err != nil {
			return err
		}
		batch.Queue(`INSERT INTO audit_events(id,time,kind,action,request_id,body)
   SELECT e->>'id',(e->>'time')::timestamptz,e->>'kind',e->'decision'->>'action',e->>'request_id',e
			FROM jsonb_array_elements($1::jsonb) e ON CONFLICT(id) DO NOTHING`, raw)
	}
	if len(reviewStats) > 0 && len(reviewStats[0]) > 0 {
		agg := aggregateReviewStats(reviewStats[0])
		if len(agg.seconds) > 0 {
			raw, err := marshalPostgresJSON(agg.seconds)
			if err != nil {
				return err
			}
			batch.Queue(`INSERT INTO review_api_requests_second(second,count)
 SELECT second,count FROM jsonb_to_recordset($1::jsonb) AS x(second timestamptz,count bigint)
 ON CONFLICT(second) DO UPDATE SET count=review_api_requests_second.count+EXCLUDED.count`, raw)
		}
		if len(agg.counts) > 0 {
			raw, err := marshalPostgresJSON(agg.counts)
			if err != nil {
				return err
			}
			batch.Queue(`INSERT INTO review_api_counts_minute(bucket,key_id,outcome,count,duration_sum_ms,duration_samples,cache_hits)
 SELECT bucket,key_id,outcome,count,duration_sum_ms,duration_samples,cache_hits
 FROM jsonb_to_recordset($1::jsonb) AS x(bucket timestamptz,key_id text,outcome text,count bigint,duration_sum_ms bigint,duration_samples bigint,cache_hits bigint)
 ON CONFLICT(bucket,key_id,outcome) DO UPDATE SET count=review_api_counts_minute.count+EXCLUDED.count,duration_sum_ms=review_api_counts_minute.duration_sum_ms+EXCLUDED.duration_sum_ms,duration_samples=review_api_counts_minute.duration_samples+EXCLUDED.duration_samples,cache_hits=review_api_counts_minute.cache_hits+EXCLUDED.cache_hits`, raw)
		}
		if len(agg.scenes) > 0 {
			raw, err := marshalPostgresJSON(agg.scenes)
			if err != nil {
				return err
			}
			batch.Queue(`INSERT INTO review_api_scene_counts_minute(bucket,key_id,scene_id,scene_name,count)
 SELECT bucket,key_id,scene_id,scene_name,count
 FROM jsonb_to_recordset($1::jsonb) AS x(bucket timestamptz,key_id text,scene_id text,scene_name text,count bigint)
 ON CONFLICT(bucket,key_id,scene_id) DO UPDATE SET count=review_api_scene_counts_minute.count+EXCLUDED.count,scene_name=EXCLUDED.scene_name`, raw)
		}
		if len(agg.latencies) > 0 {
			raw, err := marshalPostgresJSON(agg.latencies)
			if err != nil {
				return err
			}
			batch.Queue(`INSERT INTO review_api_latency_minute(bucket,upper_ms,count)
 SELECT bucket,upper_ms,count
 FROM jsonb_to_recordset($1::jsonb) AS x(bucket timestamptz,upper_ms bigint,count bigint)
 ON CONFLICT(bucket,upper_ms) DO UPDATE SET count=review_api_latency_minute.count+EXCLUDED.count`, raw)
		}
	}
	if batch.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, batch).Close()
}

func boolInt(value bool) int64 {
	if value {
		return 1
	}
	return 0
}
