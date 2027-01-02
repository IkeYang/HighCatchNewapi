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
import { Settings2, SlidersHorizontal, Undo2 } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { useMediaQuery } from '@/hooks/use-media-query'

import { Pick } from '../pools/Fields'
import { History } from '../quality/History'
import { PolicyEditor } from '../quality/PolicyEditor'
import { policySchema, type Policy, type TrialRules } from '../quality/types'
import { useAllocation } from '../source/allocation'
import { Compare } from './Compare'
import type { Profile, View } from './types'

export default function Research(view: View) {
  const { t } = useTranslation()
  const { names } = useAllocation()
  const { cfg, name, trial } = view
  const path = `/pools/${view.id}/quality`
  const [dataset, setDataset] = useState('dmit_v2')
  const archive = Object.keys(cfg.archive ?? {}).sort()
  const [alias, chooseAlias] = useState(archive[0] ?? '')
  const archived = dataset === 'archive'
  const model = archived ? alias : name
  const scope = trial?.scope ?? name
  const live = cfg.overrides?.[name] ?? cfg.group
  const baseline = cfg.profile_overrides?.[name] ?? cfg.profile
  const [profile, select] = useState<Profile>(trial?.profile ?? baseline)
  const [policy, set] = useState<Policy>(trial?.policy ?? live)
  const [withRules, enableRules] = useState(!!trial?.rules)
  const constraints: TrialRules | undefined =
    withRules && trial?.rules && dataset === 'dmit_v2'
      ? { rules: trial.rules, rules_scope: scope === '*' ? 'group' : 'model' }
      : undefined
  const [serial, flush] = useState(0)
  const [account, focus] = useState('')
  const valid = policySchema.safeParse(policy).success
  const profiles: Profile[] = [
    'conservative',
    'balanced',
    'aggressive',
    'original',
  ]
  const custom = Object.entries(policy).some(
    ([k, v]) => cfg.presets[profile][k as keyof Policy] !== v
  )
  const options = profiles.map((value) => ({ value, label: names[value] }))
  const variants = profiles
    .slice(0, 3)
    .map((p) => ({ label: names[p], profile: p, policy: cfg.presets[p] }))
  const candidate = { profile, policy, constraints, label: t('Custom') }
  const desktop = useMediaQuery('(min-width: 1152px)')
  const [editorOpen, setEditorOpen] = useState<boolean>()
  const monitor = dataset === 'monitor' || dataset === 'lab_estimate'
  return (
    <div className='@container/desk min-w-0'>
      <div className='grid min-w-0 items-start gap-4 @min-[58rem]/desk:grid-cols-[19rem_minmax(0,1fr)] @min-[80rem]/desk:grid-cols-[21rem_minmax(0,1fr)]'>
        <aside className='bg-card min-w-0 space-y-3 rounded-2xl border p-4 shadow-xs @min-[58rem]/desk:sticky @min-[58rem]/desk:top-0 @min-[58rem]/desk:max-h-[calc(100svh-10rem)] @min-[58rem]/desk:overflow-y-auto'>
          <details
            className='group/options'
            open={editorOpen ?? desktop}
            onToggle={(e) => setEditorOpen(e.currentTarget.open)}
          >
            <summary className='cursor-pointer text-sm font-semibold'>
              <SlidersHorizontal
                aria-hidden
                className='me-1 inline size-4 text-teal-700 dark:text-teal-300'
              />
              {t('Compare with saved policy')}
              <Badge variant='outline' className='ms-2'>
                v{cfg.version}
              </Badge>
              <span className='ms-2 text-xs font-medium text-teal-700 group-open/options:hidden dark:text-teal-300'>
                {custom || constraints ? t('Custom') : names[profile]}
              </span>
            </summary>
            <div className='mt-3 space-y-3'>
              <div className='grid grid-cols-2 gap-2'>
                {options.map((o) => (
                  <Button
                    key={o.value}
                    size='sm'
                    className='h-auto min-h-8 whitespace-normal'
                    variant={
                      !custom && !constraints && profile === o.value
                        ? 'default'
                        : 'outline'
                    }
                    aria-pressed={
                      !custom && !constraints && profile === o.value
                    }
                    onClick={() => {
                      select(o.value)
                      set(cfg.presets[o.value])
                      enableRules(false)
                    }}
                  >
                    {o.label}
                  </Button>
                ))}
              </div>
              <div className='flex flex-wrap items-center gap-2'>
                {(custom || !!constraints) && <Badge>{t('Custom')}</Badge>}
                <Button
                  variant='ghost'
                  size='sm'
                  onClick={() => {
                    select(baseline)
                    set(live)
                    enableRules(false)
                  }}
                >
                  <Undo2 aria-hidden />
                  {t('Restore current settings')}
                </Button>
                {trial && (
                  <Button
                    variant='outline'
                    size='sm'
                    onClick={() => {
                      select(trial.profile)
                      set(trial.policy)
                      enableRules(!!trial.rules)
                    }}
                  >
                    {t('Load draft')}
                  </Button>
                )}
                <Button
                  size='sm'
                  className='h-auto min-h-8 w-full whitespace-normal'
                  disabled={
                    !valid || archived || monitor || dataset === 'synthetic'
                  }
                  onClick={() =>
                    view.adjust({
                      scope,
                      profile,
                      policy,
                      version: cfg.version,
                      model: name,
                      rules: constraints?.rules,
                    })
                  }
                >
                  {t('Review in algorithm and weights')}
                </Button>
              </div>
              <p className='text-muted-foreground text-xs leading-relaxed'>
                {constraints
                  ? t(
                      'The candidate re-solves the recorded inputs with your custom constraints. The three presets keep the historical constraints.'
                    )
                  : t(
                      'Replay uses historical constraints. Only the selected strategy and protection curve change. No settings are saved.'
                    )}
              </p>
            </div>
          </details>
          {(archived || account || monitor) && (
            <div className='flex min-w-0 flex-wrap items-center gap-3'>
              {archived && (
                <Pick
                  label={t('Five-minute archive')}
                  value={alias}
                  items={archive.map((value) => ({ value, label: value }))}
                  onChange={chooseAlias}
                />
              )}
              {account && (
                <span className='text-sm wrap-anywhere'>{account}</span>
              )}
              {monitor && (
                <Badge
                  variant='warning'
                  className='h-auto max-w-full whitespace-normal'
                >
                  {t(
                    'Monitoring cohort only. No business account or dispatch link.'
                  )}
                </Badge>
              )}
            </div>
          )}
          <details className='border-t pt-3' open={desktop}>
            <summary className='cursor-pointer text-sm font-semibold'>
              <Settings2
                aria-hidden
                className='me-1 inline size-4 text-teal-700 dark:text-teal-300'
              />
              {t('Edit short-term policy')}
            </summary>
            <div className='mt-3 max-w-xl space-y-3'>
              <Pick
                label={t('Long-term strategy')}
                value={profile}
                items={options}
                onChange={(value) => select(value as Profile)}
              />
              <PolicyEditor
                policy={policy}
                pool={view.id}
                examples={cfg.defaults}
                edit={(k, v) => set({ ...policy, [k]: v })}
                commit={() => flush((n) => n + 1)}
              />
            </div>
          </details>
        </aside>
        <History
          gateway
          key={model}
          locateProbe={view.probe}
          locatePlan={view.linkedPlan}
          onPlan={(plan) => view.followPlan('replay', plan)}
          dataset={dataset}
          chooseDataset={setDataset}
          hasArchive={!!archive.length}
          archiveRange={cfg.archive?.[model]}
          lockDataset={false}
          path={path}
          model={model}
          modelNumber={(archived ? archive : cfg.models).indexOf(model) + 1}
          pool={view.id}
          userId={view.userId}
          channel={archived || monitor ? undefined : view.channel}
          version={cfg.version}
          policy={policy}
          profile={profile}
          constraints={constraints}
          valid={valid}
          flush={serial}
          onFocus={focus}
          onSource={() => {}}
          compare={(snapshot, id, ready) => (
            <Compare
              key={snapshot.data_id + id + JSON.stringify(candidate)}
              snapshot={snapshot}
              focus={id}
              ready={ready}
              path={path}
              variants={[...variants, candidate]}
            />
          )}
        />
      </div>
    </div>
  )
}
