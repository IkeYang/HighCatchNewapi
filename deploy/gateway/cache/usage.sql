-- Single, fixed, read-only batch. The only source identifiers come from the
-- host's verified V7 import manifest. No log rows or account secrets leave PG.
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL statement_timeout = '1200ms';
SET LOCAL lock_timeout = '150ms';
SET LOCAL idle_in_transaction_session_timeout = '3s';
SET LOCAL work_mem = '1MB';
SET LOCAL max_parallel_workers_per_gather = 0;
SET LOCAL jit = off;
WITH eligible AS MATERIALIZED (
  SELECT g.id AS gid, a.id, greatest(ag.created_at, a.created_at, now()-interval '1 hour') AS since,
         encode(sha256(convert_to(:'salt' || rtrim(btrim(a.credentials->>'base_url'), '/'), 'UTF8')
           || decode('00','hex') || convert_to(a.credentials->>'api_key','UTF8')), 'hex') AS proof
  FROM jsonb_to_recordset(:'pairs'::jsonb) AS p(id bigint, gid bigint)
  JOIN public.accounts a ON a.id=p.id
  JOIN public.account_groups ag ON ag.account_id=p.id AND ag.group_id=p.gid
  JOIN public.groups g ON g.id=p.gid
  WHERE g.id IN (42,58,92) AND g.deleted_at IS NULL AND g.status='active'
    AND a.platform='openai' AND a.type='apikey' AND a.status='active' AND a.deleted_at IS NULL
), totals AS (
  -- One reference per approved account/group, irrespective of which V7 model
  -- is currently displayed. Weight all models by their reported input tokens.
  SELECT a.gid,a.id,count(DISTINCT u.model) AS models,count(*) AS samples,
         sum(u.tokens)::bigint AS input,sum(u.cached)::bigint AS cached,
         floor(extract(epoch from max(u.created_at)))::bigint AS latest
  FROM eligible a CROSS JOIN LATERAL (
    SELECT coalesce(nullif(btrim(l.requested_model),''),nullif(btrim(l.model),''),
                    nullif(btrim(l.upstream_model),'')) AS model,
           l.input_tokens::bigint + l.cache_read_tokens + coalesce(l.cache_creation_tokens,0) AS tokens,
           l.cache_read_tokens AS cached,l.created_at
    FROM public.usage_logs l
    WHERE l.account_id=a.id AND l.group_id=a.gid AND l.created_at>=a.since AND l.created_at<now()
      AND l.upstream_model_mismatch IS NOT TRUE AND l.input_tokens>=0
      AND l.cache_read_tokens>=0 AND coalesce(l.cache_creation_tokens,0)>=0
    OFFSET 0
  ) u
  WHERE u.model IS NOT NULL AND u.tokens>0
  GROUP BY 1,2
)
SELECT jsonb_build_object('as_of',floor(extract(epoch from now()))::bigint,
 'accounts',coalesce(jsonb_agg(jsonb_build_object(
   'gid',e.gid,'id',e.id,'proof',e.proof,
   'hour',CASE WHEN t.id IS NOT NULL THEN jsonb_build_object(
       'model_count',t.models,'requests',t.samples,
       'input',t.input,'cached',t.cached,'latest',t.latest) END
 ) ORDER BY e.gid,e.id),'[]'::jsonb))
 FROM eligible e LEFT JOIN totals t ON t.gid=e.gid AND t.id=e.id;
ROLLBACK;
