/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { useMutation, useQuery } from '@tanstack/react-query'
import { History, Settings2, Undo2 } from 'lucide-react'
import { useEffect, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'

import { change, operationKey, preview, read } from '../pools/api'
import { Pick } from '../pools/Fields'
import { usePoolText } from '../pools/labels'
import type { Rules } from '../pools/types'
import { rulesSchema } from '../pools/validation'
import { PolicyEditor } from '../quality/PolicyEditor'
import { policySchema, type Policy } from '../quality/types'
import { useAllocation, type Allocation } from '../source/allocation'
import { ProfileCards } from '../source/ProfileCards'
import { Impact } from './Impact'
import { RuleEditor } from './RuleEditor'
import type { View, Comparison, Profile } from './types'

type Selection = { profile: Profile; policy: Policy; rules?: Rules }
type Action = 'save' | 'draft' | 'rollback' | 'inherit'

export default function Strategy(props: View) {
  const { t } = useTranslation()
  const { names } = useAllocation()
  const { clock } = usePoolText()
  const { cfg, name } = props
  const [scope, setScope] = useState(props.trial?.scope ?? '*')
  const [draft, setDraft] = useState<Selection | undefined>(
    () =>
      props.trial && {
        policy: props.trial.policy,
        profile: props.trial.profile,
        rules: props.trial.rules,
      }
  )
  const [savedVersion, setSavedVersion] = useState(0)
  const synchronized =
    cfg.version === props.group.version && cfg.version >= savedVersion
  const [history, setHistory] = useState<Selection[]>([])
  const [copy, setCopy] = useState('')
  const [rollback, setRollback] = useState(0)
  const [inherit, setInherit] = useState(false)
  const base = `/pools/${props.id}`
  const path = `${base}/quality`
  const sampleModel = scope === '*' ? name : scope
  const cards = useQuery({
    queryKey: [
      'scheduler',
      props.userId,
      'v7',
      props.id,
      'allocation',
      sampleModel,
      cfg.version,
    ],
    queryFn: ({ signal }) =>
      read<Allocation>(
        `${base}/allocation?window=24h&model=${encodeURIComponent(sampleModel)}`,
        signal
      ),
    retry: false,
  })
  const current = {
    profile: cfg.profile_overrides?.[scope] ?? cfg.profile,
    policy: cfg.overrides?.[scope] ?? cfg.group,
  }
  const next: Selection = draft ?? current
  const rules = props.group.models[scope]?.current
  const liveRules = rules && !rules.inherit ? rules : props.group.defaults
  // Strip model metadata before sending a full, validated set of rules to
  // a different scope. Keep inherited rules inherited on normal preset edits.
  const effectiveRules = rulesSchema.safeParse(liveRules).data
  const originalRules = rulesSchema.safeParse(cfg.rule_defaults).data
  function customRules(r?: Rules) {
    return originalRules
      ? JSON.stringify(rulesSchema.safeParse(r ?? effectiveRules).data) !==
          JSON.stringify(originalRules)
      : !!r
  }
  function customCurve(s: Selection) {
    return Object.keys(s.policy).some(
      (k) =>
        s.policy[k as keyof Policy] !==
        cfg.presets[s.profile][k as keyof Policy]
    )
  }
  function isCustom(s: Selection) {
    return customCurve(s) || customRules(s.rules)
  }
  const rulesValid = rulesSchema.safeParse(next.rules ?? liveRules).success
  const valid = policySchema.safeParse(next.policy).success && rulesValid
  const targets = [
    { value: '*', label: t('Entire group') },
    ...cfg.models.map((value) => ({ value, label: value })),
  ]
  const versions = cfg.versions?.filter((v) => v.model === scope) ?? []
  function reset() {
    setDraft(undefined)
    setHistory([])
    setRollback(0)
    setInherit(false)
  }
  function load(v: Selection) {
    setHistory((h) => [...h.slice(-30), shown])
    setDraft(v)
    setInherit(false)
    setRollback(0)
  }
  function command(action: Action, target = scope, selection = next) {
    const data = { base_version: cfg.version, model: target, operation: action }
    if (action === 'rollback') return { ...data, target_version: rollback }
    if (action === 'inherit') return { ...data, profile: 'inherit' }
    if (target !== scope || action === 'draft') {
      return { ...data, ...selection, rules: selection.rules ?? effectiveRules }
    }
    return { ...data, ...selection }
  }
  function action(): Action {
    if (rollback) return 'rollback'
    if (inherit) return 'inherit'
    return 'save'
  }
  const input = JSON.stringify(command(action()))
  const [debounced, settle] = useState(input)
  useEffect(() => {
    const timer = setTimeout(() => settle(input), 220)
    return () => clearTimeout(timer)
  }, [input])
  const impact = useQuery({
    queryKey: ['scheduler', props.userId, 'v7', props.id, 'preview', debounced],
    queryFn: ({ signal }) =>
      preview<Comparison>(`${path}/preview`, JSON.parse(debounced), signal),
    enabled: synchronized && valid && props.sensitive && input === debounced,
    refetchInterval: 60000,
    refetchIntervalInBackground: false,
    retry: false,
    gcTime: 0,
    meta: { errorToast: false },
  })
  const result =
    input === debounced && valid && synchronized ? impact.data : undefined
  const restored = rollback || inherit ? result?.next : undefined
  const shown: Selection = restored
    ? {
        profile:
          restored.profile === 'inherit'
            ? cfg.profile
            : (restored.profile ?? current.profile),
        policy: restored.policy,
        rules: restored.rules,
      }
    : next
  const selected = rollback || inherit ? restored?.policy : shown.policy
  const custom = isCustom(shown)
  const write = useMutation({
    mutationFn: async ({ op, target }: { op: Action; target?: string }) => {
      const cmd = command(op, target, shown)
      const check =
        op === action() && !target
          ? result
          : await preview<Comparison>(`${path}/preview`, cmd)
      if (!check) throw new Error(t('Refresh preview'))
      return change(
        `${path}/policy`,
        'put',
        {
          ...cmd,
          input_digest: check.input_digest,
          reason: `V7 ${op} · ${cmd.model}`,
        },
        operationKey()
      )
    },
    onSuccess: (data) => {
      setSavedVersion(data.version)
      reset()
      props.update()
      toast.success(t('Saved'))
    },
    onError: () => void impact.refetch(),
  })
  if (cards.isPending) return <LoadingState inline />
  if (!cards.data) {
    return <Button onClick={() => void cards.refetch()}>{t('Retry')}</Button>
  }
  const editable = props.sensitive && !write.isPending && synchronized
  const saved = cfg.drafts?.[scope]
  const last = versions[1]
  return (
    <div className='space-y-4'>
      <div className='bg-card flex flex-wrap items-center gap-2 rounded-2xl border p-3 shadow-xs'>
        <Pick
          compact
          label={t('Apply to')}
          value={scope}
          items={targets}
          onChange={(s) => {
            reset()
            setScope(s)
            setCopy('')
          }}
        />
        <Badge variant='secondary'>
          {custom ? t('Custom') : names[shown.profile]}
        </Badge>
        <Button
          size='sm'
          variant='outline'
          disabled={!history.length}
          onClick={() => {
            setDraft(history.at(-1))
            setHistory(history.slice(0, -1))
            setRollback(0)
            setInherit(false)
          }}
        >
          <Undo2 aria-hidden />
          {t('Undo')}
        </Button>
        <Button
          size='sm'
          variant='outline'
          onClick={() =>
            load({
              profile: 'balanced',
              policy: cfg.defaults[props.id],
              rules: customRules() ? originalRules : undefined,
            })
          }
        >
          {t('Restore defaults')}
        </Button>
        {scope !== '*' &&
          (cfg.overrides?.[scope] ||
            cfg.profile_overrides?.[scope] ||
            (rules && !rules.inherit)) && (
            <Button
              size='sm'
              variant='outline'
              onClick={() => {
                reset()
                setInherit(true)
              }}
            >
              {t('Restore inheritance')}
            </Button>
          )}
        <Button
          variant='outline'
          size='sm'
          disabled={!valid || !selected}
          onClick={() => {
            if (!selected) return
            const profile = shown.profile
            props.study({
              policy: selected,
              profile: cfg.presets[profile] ? profile : cfg.profile,
              version: cfg.version,
              scope,
              model: scope === '*' ? name : scope,
              rules: shown.rules,
            })
          }}
        >
          <History aria-hidden />
          {t('Replay real history')}
        </Button>
        <Button
          className='ms-auto'
          disabled={!editable || !result || impact.isFetching}
          onClick={() => write.mutate({ op: action() })}
        >
          {t('Apply to')} {scope === '*' ? props.id : scope}
        </Button>
      </div>
      <ProfileCards
        data={{ ...cards.data, selected: current.profile }}
        currentCustom={isCustom(current)}
        selected={customCurve(next) || rollback || inherit ? '' : next.profile}
        disabled={!editable}
        pick={(profile) =>
          load({ profile, policy: cfg.presets[profile], rules: shown.rules })
        }
      />
      <div className='text-muted-foreground text-xs leading-relaxed'>
        {t(
          'The three percentages mix feasible plans. Each preset also loads this group’s protection curve.'
        )}
      </div>
      {rollback > 0 && (
        <Badge>
          {t('Restore version')} {rollback}
        </Badge>
      )}
      {inherit && <Badge>{t('Using pool defaults')}</Badge>}
      {!rulesValid && (
        <p role='alert' className='text-destructive text-sm'>
          {t('Invalid parameters')}
        </p>
      )}
      {impact.isError && (
        <Button variant='outline' onClick={() => void impact.refetch()}>
          {t('Preview failed. Check the constraints or refresh.')}
        </Button>
      )}
      {result && selected && (
        <Impact
          view={props}
          result={result}
          before={current.policy}
          after={selected}
        />
      )}
      <details className='bg-card rounded-2xl border p-4 shadow-xs'>
        <summary className='cursor-pointer text-sm font-semibold'>
          <Settings2
            aria-hidden
            className='me-1 inline size-4 text-teal-700 dark:text-teal-300'
          />
          {t('Advanced settings')}
        </summary>
        <div className='mt-4 grid gap-5 lg:grid-cols-[minmax(300px,420px)_minmax(0,1fr)]'>
          <PolicyEditor
            policy={shown.policy}
            pool={props.id}
            examples={cfg.defaults}
            edit={(key, value) =>
              load({ ...shown, policy: { ...shown.policy, [key]: value } })
            }
            commit={() => settle(input)}
          />
          <div className='space-y-4'>
            <Pick
              label={t('Long-term strategy')}
              value={shown.profile}
              items={Object.entries(names).map(([value, label]) => ({
                value,
                label,
              }))}
              onChange={(p) => load({ ...shown, profile: p as Profile })}
            />
            <RuleEditor
              id={props.id}
              value={shown.rules ?? liveRules}
              edit={(rules) =>
                load({
                  ...shown,
                  rules: {
                    thresholds: rules.thresholds,
                    weights: rules.weights,
                    limits: rules.limits,
                    reserve_bp: rules.reserve_bp,
                  },
                })
              }
            />
            <Button
              variant='outline'
              onClick={() => props.navigateTab('inputs', sampleModel)}
            >
              {t('Manual overrides')}
            </Button>
          </div>
        </div>
      </details>
      <div className='flex flex-wrap items-center gap-2'>
        <Button
          size='sm'
          variant='outline'
          disabled={!editable || !valid || !selected}
          onClick={() => write.mutate({ op: 'draft' })}
        >
          {t('Save custom scheme')}
        </Button>
        {saved && (
          <Button
            size='sm'
            variant='outline'
            onClick={() =>
              load({
                profile: cfg.profile_drafts?.[scope] ?? current.profile,
                policy: saved,
                rules: cfg.rule_drafts?.[scope],
              })
            }
          >
            {t('Load draft')}
          </Button>
        )}
        <Pick
          compact
          label={t('Target model')}
          placeholder={t('Target model')}
          value={copy}
          items={targets.filter((x) => x.value !== '*' && x.value !== scope)}
          onChange={setCopy}
        />
        <Button
          size='sm'
          variant='outline'
          disabled={!editable || !valid || !selected || !copy || copy === scope}
          onClick={() => write.mutate({ op: 'save', target: copy })}
        >
          {t('Copy to model')}
        </Button>
        {last && (
          <Button
            variant='outline'
            size='sm'
            onClick={() => {
              reset()
              setRollback(last.version)
            }}
          >
            {t('Restore previous version')}
          </Button>
        )}
      </div>
      <details className='rounded-xl border p-4'>
        <summary className='cursor-pointer text-sm'>
          {t('Version history')} ({versions.length})
        </summary>
        {versions.map((v) => (
          <div
            className='flex flex-wrap items-center gap-3 border-b py-2 text-sm'
            key={v.version}
          >
            v{v.version} · {clock((v.stamp_ms ?? 0) / 1000)} · {v.model}
            <Button
              variant='outline'
              size='sm'
              onClick={() => {
                reset()
                setRollback(v.version)
              }}
            >
              {t('Preview')}
            </Button>
          </div>
        ))}
      </details>
    </div>
  )
}
