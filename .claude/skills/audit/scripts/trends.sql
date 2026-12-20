-- What happened in the window against the 14 days before it, per day.
-- Usage: psql "$DBURL" -X -At -F ' | ' -v since="'<window start>'" -f trends.sql
-- Each line: metric | detail | per day in the window | per day in the 14 days
-- before | ratio | flag. The flag « !! » marks a ratio under 0.5 or over 2 on a
-- metric that had at least 5 a day on one side: read these lines first. A
-- metric absent from the window (ratio 0) is a part of the pipeline that
-- stopped; one absent before is new.
\set QUIET on
WITH bounds AS (
  SELECT :since::timestamptz AS w0, now() AS w1,
         :since::timestamptz - interval '14 days' AS b0,
         GREATEST(extract(epoch FROM now() - :since::timestamptz) / 86400.0, 0.04) AS wdays
), ev AS (
  -- one row per event: metric, detail, time, weight
  SELECT 'facts stored' m, fs.source_type d, f.created_at t, 1.0 v
    FROM facts f JOIN LATERAL (SELECT source_type FROM fact_sources WHERE fact_id = f.id ORDER BY id LIMIT 1) fs ON true, bounds
    WHERE f.created_at >= b0
  UNION ALL SELECT 'documents fetched', source_type || ' / ' || state, fetched_at, 1 FROM source_documents, bounds WHERE fetched_at >= b0
  UNION ALL SELECT 'contradictions detected', '', COALESCE(detected_at, created_at), 1 FROM contradictions, bounds WHERE COALESCE(detected_at, created_at) >= b0
  UNION ALL SELECT 'contradictions reviewed', verdict, reviewed_at, 1 FROM contradiction_reviews, bounds WHERE reviewed_at >= b0
  UNION ALL SELECT 'collection tasks ended', plugin || ' / ' || status, finished_at, 1 FROM collection_tasks, bounds WHERE finished_at >= b0
  UNION ALL SELECT 'facts of the tasks', plugin, finished_at, facts FROM collection_tasks, bounds WHERE finished_at >= b0 AND status = 'done'
  UNION ALL SELECT 'requests to the sites', source || ' / ' || outcome, at, 1 FROM fetch_log, bounds WHERE at >= b0
  UNION ALL SELECT 'llm ' || metric, split_part(target, '/', 2), created_at, value FROM job_metrics, bounds
    WHERE job_type = 'llm_usage' AND metric IN ('calls', 'failed', 'cost_usd') AND created_at >= b0
  UNION ALL SELECT 'maintenance passes', '', created_at, 1 FROM job_metrics, bounds WHERE job_type = 'maintenance' AND metric = 'duration_seconds' AND created_at >= b0
  UNION ALL SELECT 'maintenance hours', '', created_at, value / 3600.0 FROM job_metrics, bounds WHERE job_type = 'maintenance' AND metric = 'duration_seconds' AND created_at >= b0
  UNION ALL SELECT 'detection ' || metric, '', created_at, value FROM job_metrics, bounds WHERE job_type = 'contradictions-detect' AND created_at >= b0
  UNION ALL SELECT 'feeds recorded', metric, created_at, value FROM job_metrics, bounds WHERE job_type = 'feed' AND created_at >= b0
  UNION ALL SELECT 'digests sent', '', created_at, 1 FROM job_metrics, bounds WHERE job_type = 'digest' AND created_at >= b0 AND metric = (SELECT min(metric) FROM job_metrics WHERE job_type = 'digest')
  UNION ALL SELECT 'users created', provider, created_at, 1 FROM app_users, bounds WHERE created_at >= b0
  UNION ALL SELECT 'likes', target_kind, created_at, 1 FROM feed_likes, bounds WHERE created_at >= b0
  UNION ALL SELECT 'reports', status, created_at, 1 FROM user_reports, bounds WHERE created_at >= b0
  UNION ALL SELECT 'persons created', entity_type, created_at, 1 FROM persons, bounds WHERE created_at >= b0
), agg AS (
  SELECT m, d,
         sum(v) FILTER (WHERE t >= w0) / max(wdays) AS win,
         sum(v) FILTER (WHERE t < w0) / 14.0 AS before
  FROM ev, bounds GROUP BY m, d
)
SELECT m, d, round(COALESCE(win, 0)::numeric, 1), round(COALESCE(before, 0)::numeric, 1),
       CASE WHEN COALESCE(before, 0) = 0 THEN 'new' ELSE round((COALESCE(win, 0) / before)::numeric, 2)::text END,
       CASE WHEN GREATEST(COALESCE(win, 0), COALESCE(before, 0)) >= 5
             AND (COALESCE(before, 0) = 0 OR COALESCE(win, 0) / before < 0.5 OR COALESCE(win, 0) / before > 2) THEN '!!' ELSE '' END
FROM agg ORDER BY m, GREATEST(COALESCE(win, 0), COALESCE(before, 0)) DESC;

-- The seats: the highest share of the 7-day window each seat reached, in the
-- window and before (a seat at its limit is not read, so 100 does not show).
SELECT 'seat 7-day percent (max)', target,
       round(max(value) FILTER (WHERE created_at >= :since::timestamptz)::numeric, 0),
       round(max(value) FILTER (WHERE created_at < :since::timestamptz)::numeric, 0), '', ''
FROM job_metrics WHERE job_type = 'seat_usage' AND metric = 'seven_day_percent'
  AND created_at >= :since::timestamptz - interval '14 days' GROUP BY target ORDER BY target;

-- The quality gauges the maintenance pass records: the latest value against
-- the latest value before the window.
SELECT 'quality gauge', q.metric,
       (SELECT round(value::numeric, 0) FROM job_metrics WHERE job_type = 'quality' AND metric = q.metric ORDER BY created_at DESC LIMIT 1),
       (SELECT round(value::numeric, 0) FROM job_metrics WHERE job_type = 'quality' AND metric = q.metric AND created_at < :since::timestamptz ORDER BY created_at DESC LIMIT 1), '', ''
FROM (SELECT DISTINCT metric FROM job_metrics WHERE job_type = 'quality' AND created_at >= :since::timestamptz - interval '14 days') q ORDER BY 2;
