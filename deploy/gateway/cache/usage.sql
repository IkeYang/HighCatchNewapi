-- One read-only batch. Only current, approved V7 links can receive a
-- reference. Other groups contribute tokens, never identities or log rows.
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL statement_timeout = '1200ms';
SET LOCAL lock_timeout = '150ms';
SET LOCAL idle_in_transaction_session_timeout = '3s';
SET LOCAL work_mem = '1MB';
SET LOCAL max_parallel_workers_per_gather = 0;
SET LOCAL jit = off;
WITH eligible AS MATERIALIZED (
  -- The approved V7 destination and the live SUB membership are distinct.
  -- A move on SUB affects only the comparison for that group.
  SELECT p.gid, a.id, CASE WHEN g.status='active' AND g.deleted_at IS NULL
                           THEN ag.created_at END AS joined,
         greatest(a.created_at, date_trunc('second',now())-interval '1 hour') AS since,
         encode(sha256(convert_to(:'salt' || rtrim(btrim(a.credentials->>'base_url'), '/'), 'UTF8')
           || decode('00','hex') || convert_to(a.credentials->>'api_key','UTF8')), 'hex') AS proof
  FROM jsonb_to_recordset(:'pairs'::jsonb) AS p(id bigint, gid bigint)
  JOIN public.accounts a ON a.id=p.id
  LEFT JOIN public.account_groups ag ON ag.account_id=p.id AND ag.group_id=p.gid
  LEFT JOIN public.groups g ON g.id=p.gid
  WHERE p.gid IN (42,58,92)
    AND a.platform='openai' AND a.type='apikey' AND a.status='active' AND a.deleted_at IS NULL
), totals AS MATERIALIZED (
  -- Drive the indexed hourly scan once per account, even if it belongs to
  -- several V7 pools. A missing group match still contributes to the total.
  SELECT a.id, m.gid, grouping(m.gid) AS site,
         jsonb_build_object('model_count',count(DISTINCT u.model),'requests',count(*),
           'input',sum(u.tokens)::bigint,'cached',sum(u.cached)::bigint,
           'latest',floor(extract(epoch from max(u.created_at)))::bigint) AS hour
  FROM (SELECT DISTINCT id,since FROM eligible) a CROSS JOIN LATERAL (
    SELECT coalesce(nullif(btrim(l.requested_model),''),nullif(btrim(l.model),''),
                    nullif(btrim(l.upstream_model),'')) AS model,
           l.input_tokens::bigint + l.cache_read_tokens + coalesce(l.cache_creation_tokens,0) AS tokens,
           l.cache_read_tokens AS cached,l.created_at,l.group_id
    FROM public.usage_logs l
    WHERE l.account_id=a.id AND l.created_at>=a.since AND l.created_at<date_trunc('second',now())
      AND l.upstream_model_mismatch IS NOT TRUE AND l.input_tokens>=0
      AND l.cache_read_tokens>=0 AND coalesce(l.cache_creation_tokens,0)>=0
    OFFSET 0
  ) u
  LEFT JOIN eligible m ON m.id=a.id AND m.gid=u.group_id AND u.created_at>=m.joined
  WHERE u.model IS NOT NULL AND u.tokens>0
  GROUP BY GROUPING SETS ((a.id), (a.id,m.gid))
)
SELECT jsonb_build_object('as_of',floor(extract(epoch from now()))::bigint,
 'accounts',coalesce(jsonb_agg(jsonb_build_object(
   'gid',e.gid,'id',e.id,'proof',e.proof,'hour',s.hour,'group_hour',g.hour
 ) ORDER BY e.gid,e.id),'[]'::jsonb))
 FROM eligible e
 LEFT JOIN totals s ON s.id=e.id AND s.site=1
 LEFT JOIN totals g ON g.id=e.id AND g.gid=e.gid AND g.site=0;
ROLLBACK;
