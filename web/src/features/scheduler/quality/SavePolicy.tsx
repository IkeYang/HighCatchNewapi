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
import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { getServerErrorMessage } from '@/lib/server-error-message'

import { preview } from '../pools/api'
import { ConfirmChange } from '../pools/ConfirmChange'
import { Pick } from '../pools/Fields'
import type { Action, PoolId } from '../pools/types'
import {
  policySchema,
  type Change,
  type Config,
  type Impact,
  type Policy,
  type Version,
} from './types'
import { useText } from './use-text'

type Props = {
  config: Config
  pool: PoolId
  path: string
  scope: string
  policy: Policy
  saved: Policy
  valid: boolean
  dirty: boolean
  disabled: boolean
  discard: () => void
  reload: () => void
  load: (p: Policy) => void
  onSuccess: (
    version: number,
    operation: Change['operation'],
    next: Policy
  ) => void
}

function comparable(policy: Policy) {
  return JSON.stringify(policySchema.safeParse(policy).data)
}

export function SavePolicy(props: Props) {
  const { t } = useTranslation()
  const { describe, pct, clock } = useText()
  const cfg = props.config
  const group = props.scope === '*'
  const [action, setAction] = useState<Action>()
  const [target, setTarget] = useState('')
  const [importFailed, setImportFailed] = useState(false)
  const draft = cfg.drafts?.[props.scope]
  const versions = (cfg.versions ?? []).filter((v) => v.model === props.scope)
  const selected = versions.find((v) => String(v.version) === target)
  const probe = useMutation({
    mutationFn: (body: Change) =>
      preview<Impact>(`${props.path}/preview`, body),
    retry: false,
    meta: { errorToast: false },
  })
  const blocked = props.disabled || probe.isPending || !props.valid
  const save = group
    ? t('Save to group {{id}}', { id: props.pool })
    : t('Save model override')
  const titles = {
    save,
    draft: t('Save draft only'),
    inherit: t('Restore inheritance'),
    rollback: t('Roll back as a new version'),
  }
  const context = [props.scope, cfg.version, comparable(props.policy)].join('|')
  const [ready, setReady] = useState('')
  function prepare(operation: Change['operation'], old?: Version) {
    if (blocked) return
    const body: Change = {
      model: props.scope,
      base_version: cfg.version,
      operation,
    }
    if (operation === 'save' || operation === 'draft') {
      body.policy = policySchema.parse(props.policy)
    }
    if (old) body.target_version = old.version
    const restoreGroup = operation === 'inherit' || old?.inherit
    const next = restoreGroup ? cfg.group : (old?.policy ?? props.policy)
    const changes = (Object.keys(props.saved) as (keyof Policy)[])
      .filter((key) => props.saved[key] !== next[key])
      .map((key) => `${key} ${props.saved[key]} → ${next[key]}`)
      .join(', ')
    probe.mutate(body, {
      onSuccess: (result) => {
        setReady(context)
        setAction({
          title: titles[operation],
          detail: [
            [
              props.pool,
              props.scope,
              `v${cfg.version}`,
              old ? `← v${old.version}` : '',
            ]
              .filter(Boolean)
              .join(' · '),
            changes,
            `${t('Affected models')} · ${result.targets?.join(', ') || '—'}`,
            `${t('Preserved overrides')} · ${
              result.preserved?.join(', ') || '—'
            }`,
            ...Object.entries(result.shares ?? {})
              .filter(([, values]) => values?.length)
              .map(([name, values]) =>
                [
                  name,
                  t('Largest estimated target'),
                  result.before?.[name]?.length
                    ? pct(100 * Math.max(...result.before[name]))
                    : '—',
                  '→',
                  pct(100 * Math.max(...values)),
                ].join(' ')
              ),
            ...(result.warnings ?? []).map(describe),
            operation === 'draft'
              ? t('No traffic changes until you publish.')
              : t('Publishing does not change the execution mode.'),
          ]
            .filter(Boolean)
            .join(' / '),
          url: `${props.path}/policy`,
          body: { ...body, input_digest: result.input_digest },
          danger: operation !== 'draft' && cfg.enabled,
          defaultReason: titles[operation],
          onConflict: props.reload,
          onSuccess: (data) =>
            props.onSuccess(
              data.version,
              operation,
              operation === 'draft' ? props.saved : next
            ),
        })
      },
    })
  }
  async function importDraft(file: File) {
    try {
      if (file.size > 16384) throw new Error()
      const json = JSON.parse(await file.text())
      const policy =
        json?.schema === 'highcatch.quality.v3'
          ? json.groups?.[props.pool]
          : json
      props.load(policySchema.parse(policy))
      setImportFailed(false)
    } catch {
      setImportFailed(true)
    }
  }
  return (
    <>
      <div className='flex flex-wrap gap-2'>
        <Button
          variant='ghost'
          size='sm'
          disabled={!props.dirty}
          onClick={props.discard}
        >
          {t('Discard')}
        </Button>
        <Button
          variant='outline'
          size='sm'
          disabled={blocked || !props.dirty}
          onClick={() => prepare('draft')}
        >
          {titles.draft}
        </Button>
        <Button
          size='sm'
          disabled={
            blocked ||
            (!props.dirty && (group || !!cfg.overrides?.[props.scope]))
          }
          onClick={() => prepare('save')}
        >
          {save}
        </Button>
      </div>
      <details className='w-full text-xs'>
        <summary className='cursor-pointer'>
          {t('Drafts, inheritance and version history')}
        </summary>
        <div className='mt-2 flex flex-wrap items-end gap-2'>
          <label className='min-w-0'>
            {t('Import policy draft (JSON)')}
            <Input
              type='file'
              accept='.json'
              disabled={props.dirty}
              onChange={(e) => {
                const file = e.currentTarget.files?.[0]
                if (file) void importDraft(file)
                e.currentTarget.value = ''
              }}
            />
          </label>
          {importFailed && <p role='alert'>{t('Invalid policy draft')}</p>}
          {draft && (
            <Button
              variant='outline'
              disabled={props.dirty}
              onClick={() => props.load(draft)}
            >
              {t('Load draft')}
            </Button>
          )}
          {!group && cfg.overrides?.[props.scope] && (
            <Button
              variant='outline'
              disabled={blocked || props.dirty}
              onClick={() => prepare('inherit')}
            >
              {titles.inherit}
            </Button>
          )}
          <Pick
            label={t('Version history')}
            value={selected ? target : ''}
            onChange={setTarget}
            items={versions.map((v) => ({
              value: String(v.version),
              label: `v${
                v.version
              }${v.inherit ? ` · ${t('Inherits group defaults')}` : ''}`,
            }))}
          />
          {selected && (
            <span className='text-muted-foreground'>
              {clock(selected.stamp_ms)} · {t('Operator')} #
              {selected.actor_id ?? '—'}
            </span>
          )}
          <Button
            variant='outline'
            disabled={blocked || !selected || props.dirty}
            onClick={() => prepare('rollback', selected)}
          >
            {titles.rollback}
          </Button>
          <Button variant='ghost' onClick={props.reload}>
            {t('Reload')}
          </Button>
        </div>
      </details>
      {probe.isError && (
        <div role='alert' className='text-destructive text-xs'>
          {getServerErrorMessage(probe.error, t('Operation failed'))}
          <Button variant='outline' size='sm' onClick={props.reload}>
            {t('Reload')}
          </Button>
        </div>
      )}
      {action && ready === context && (
        <ConfirmChange
          action={action}
          close={() => setAction(undefined)}
          allowed={!props.disabled}
        />
      )}
    </>
  )
}
