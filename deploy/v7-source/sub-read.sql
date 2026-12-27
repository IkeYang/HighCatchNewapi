-- Private host-side adapter only. psql variables are validated integer IDs.
-- No user keys, conversations, request bodies, IPs, or client IDs are selected.
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL statement_timeout = '1300ms';
SET LOCAL lock_timeout = '200ms';
SET LOCAL idle_in_transaction_session_timeout = '3s';
SET LOCAL work_mem = '1MB';
SET LOCAL max_parallel_workers_per_gather = 0;
SET LOCAL jit = off;

WITH eligible AS MATERIALIZED (
 SELECT a.id, a.name, a.priority, a.concurrency, a.rate_multiplier, a.credentials, a.extra,
        a.parent_account_id, a.proxy_id, ag.allowed_models, g.model_allowlist
 FROM public.accounts a
 JOIN public.account_groups ag ON ag.account_id = a.id
 JOIN public.groups g ON g.id = ag.group_id
 WHERE ag.group_id = :'gid'::bigint AND ag.group_id IN (42,58,92)
 AND a.platform = 'openai' AND a.type = 'apikey' AND a.deleted_at IS NULL
 AND a.status = 'active' AND a.schedulable AND a.priority <= 5
 AND g.status = 'active' AND g.deleted_at IS NULL
 AND (a.rate_limit_reset_at IS NULL OR a.rate_limit_reset_at <= now())
 AND (a.overload_until IS NULL OR a.overload_until <= now())
 AND (a.temp_unschedulable_until IS NULL OR a.temp_unschedulable_until <= now())
 AND (a.expires_at IS NULL OR a.expires_at > now() OR NOT a.auto_pause_on_expired)
 ORDER BY a.id LIMIT 65
), selected AS MATERIALIZED (
 SELECT a.*, rtrim(btrim(a.credentials->>'base_url'),'/') AS base,
        a.credentials->>'api_key' AS secret,
        (a.parent_account_id IS NOT NULL OR a.proxy_id IS NOT NULL
         OR coalesce(a.allowed_models NOT IN ('null'::jsonb,'[]'::jsonb),false)
         OR coalesce((a.model_allowlist->>'enabled')::boolean,false)
         OR coalesce((a.credentials->>'header_override_enabled')::boolean,false)
         OR NOT coalesce((a.extra->>'openai_responses_supported')::boolean,false)
         OR coalesce(a.extra ?| ARRAY['quota_limit','quota_daily_limit','quota_weekly_limit'],false)
         OR EXISTS(SELECT 1 FROM jsonb_each(a.extra->'model_rate_limits') AS k
             WHERE (k.value->>'rate_limit_reset_at')::timestamptz > now())) AS restricted
 FROM eligible a
), sampled AS MATERIALIZED (
 -- Both indexed lookups are capped before any per-group processing.
 SELECT a.id,u.* FROM selected a
 CROSS JOIN LATERAL (
   SELECT l.group_id,l.created_at,
          coalesce(nullif(btrim(l.requested_model),''),l.model) AS model,
          coalesce(nullif(btrim(l.upstream_model),''),l.model) AS actual,
          (l.input_tokens::bigint + coalesce(l.cache_read_tokens,0) + coalesce(l.cache_creation_tokens,0)) AS tokens,
          l.cache_read_tokens AS cached,l.total_cost,l.actual_cost,l.account_stats_cost,
          coalesce(l.account_rate_multiplier,a.rate_multiplier) AS multiplier
   FROM public.usage_logs l
   WHERE l.account_id=a.id AND l.created_at >= now()-interval '24h' AND l.created_at < now()
   ORDER BY l.created_at DESC LIMIT 160
 ) u WHERE :'ids'='{}' AND NOT a.restricted
), failed AS MATERIALIZED (
 SELECT a.id,f.* FROM selected a CROSS JOIN LATERAL (
   SELECT e.group_id,e.created_at,coalesce(nullif(btrim(e.requested_model),''),e.model) AS model,
          coalesce(nullif(btrim(e.upstream_model),''),e.model) AS actual,
          e.upstream_status_code AS status
   FROM public.ops_error_logs e
   WHERE e.account_id=a.id AND e.created_at>=now()-interval '24h' AND e.created_at < now()
   ORDER BY e.created_at DESC LIMIT 40
 ) f WHERE :'ids'='{}' AND NOT a.restricted
), windows AS (
 SELECT a.id,greatest(
  coalesce((SELECT min(created_at) FROM sampled l WHERE l.id=a.id HAVING count(*)=160),now()-interval '24h'),
  coalesce((SELECT min(created_at) FROM failed l WHERE l.id=a.id HAVING count(*)=40),now()-interval '24h')
 ) AS since FROM selected a
), totals AS (
 SELECT u.id,u.model,u.actual,count(*) AS delivered,sum(u.tokens) AS tokens,sum(u.cached) AS cached,
        sum(u.total_cost) AS list_cost,sum(u.actual_cost) AS billed,
        CASE WHEN bool_and(coalesce(u.account_stats_cost,0)>0)
             THEN sum(u.account_stats_cost)
             ELSE sum(u.total_cost*u.multiplier) END AS reference_cost,
        NOT bool_and(coalesce(u.account_stats_cost,0)>0) AS multiplier_only
 FROM sampled u JOIN windows w ON w.id=u.id AND u.created_at>=w.since
 WHERE u.group_id=:'gid'::bigint AND u.tokens>0 AND u.cached>=0 AND u.cached<=u.tokens
 AND u.total_cost>0 AND u.actual_cost>=0 AND length(u.model)<=128 AND length(u.actual)<=128
 GROUP BY 1,2,3
), hour_totals AS (
 -- Cache weighting uses every valid model row in the last hour. This separate
 -- indexed aggregate is intentionally independent of the 24h replay cap above.
 SELECT a.id,u.model,u.actual,sum(u.tokens) AS tokens,sum(u.cached) AS cached
 FROM selected a
 CROSS JOIN LATERAL (
   SELECT l.group_id,
          coalesce(nullif(btrim(l.requested_model),''),l.model) AS model,
          coalesce(nullif(btrim(l.upstream_model),''),l.model) AS actual,
          (l.input_tokens::bigint + coalesce(l.cache_read_tokens,0) + coalesce(l.cache_creation_tokens,0)) AS tokens,
          l.cache_read_tokens AS cached
   FROM public.usage_logs l
   WHERE l.account_id=a.id AND l.created_at>=now()-interval '1 hour' AND l.created_at<now()
 ) u
 WHERE :'ids'='{}' AND NOT a.restricted
   AND u.group_id=:'gid'::bigint AND u.tokens>0 AND u.cached>=0 AND u.cached<=u.tokens
   AND length(u.model)<=128 AND length(u.actual)<=128
 GROUP BY 1,2,3
), errors AS (
 SELECT e.id,e.model,e.actual,count(*) AS failures
 FROM failed e JOIN windows w ON w.id=e.id AND e.created_at>=w.since
 WHERE e.group_id=:'gid'::bigint AND e.status>=400 GROUP BY 1,2,3
)
SELECT jsonb_build_object('group_id',:'gid'::bigint,
 'group_rate',(SELECT rate_multiplier FROM public.groups WHERE id=:'gid'::bigint AND deleted_at IS NULL AND status='active' AND id IN (42,58,92)),
 'as_of',floor(extract(epoch from now()))::bigint,
 'accounts',coalesce(jsonb_agg(jsonb_build_object(
 'id',a.id,'name',left(a.name,121),'priority',a.priority,'concurrency',a.concurrency,'base',left(a.base,257),
 'restricted',a.restricted OR a.secret IS NULL OR length(a.secret) NOT BETWEEN 6 AND 4096
       OR a.secret~'[[:cntrl:][:space:]]' OR a.base IS NULL OR length(a.credentials->>'model_mapping')>24576,
 'cache_samples_1h',coalesce((SELECT jsonb_agg(jsonb_build_object(
   'model',h.model,'actual',h.actual,'tokens',h.tokens,'cached',h.cached
   ) ORDER BY h.model,h.actual) FROM hour_totals h WHERE h.id=a.id),'[]'::jsonb),
 'mapping',CASE WHEN length(a.credentials->>'model_mapping')<=24576 THEN a.credentials->'model_mapping' END,
 'fingerprint',encode(sha256(convert_to(a.base,'UTF8')||decode('00','hex')||convert_to(a.secret,'UTF8')),'hex'),
 'secret',CASE WHEN a.id=ANY(:'ids'::bigint[]) AND NOT a.restricted AND length(a.secret) BETWEEN 6 AND 4096 THEN a.secret END,
 'samples',coalesce((SELECT jsonb_agg(jsonb_build_object(
    'model',t.model,'actual',t.actual,'delivered',t.delivered,'failures',coalesce(e.failures,0),
    'tokens',t.tokens,'cached',t.cached,'reference',t.reference_cost,'list',t.list_cost,
    'billed',t.billed,'multiplier_only',t.multiplier_only
   ) ORDER BY t.model,t.actual)
   FROM totals t LEFT JOIN errors e USING(id,model,actual) WHERE t.id=a.id),'[]'::jsonb)
 ) ORDER BY a.id),'[]'::jsonb)) FROM selected a;
ROLLBACK;
