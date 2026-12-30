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
import { useId, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { cn } from '@/lib/utils'

import { usePoolText } from './labels'

export function Pick(props: {
  label: string
  value: string
  items: { value: string; label: string }[]
  onChange: (value: string) => void
  disabled?: boolean
  compact?: boolean
  placeholder?: string
}) {
  const id = useId()
  return (
    <div className='flex min-w-0 flex-col gap-1.5'>
      {!props.compact && (
        <label
          className='text-muted-foreground text-xs font-medium'
          htmlFor={id}
        >
          {props.label}
        </label>
      )}
      <Select
        items={props.items}
        value={props.value || null}
        disabled={props.disabled || !props.items.length}
        onValueChange={(v) => {
          if (v != null) props.onChange(v)
        }}
      >
        <SelectTrigger
          id={id}
          aria-label={props.label}
          className='w-full min-w-0'
        >
          <SelectValue placeholder={props.placeholder ?? props.label} />
        </SelectTrigger>
        <SelectContent>
          {props.items.map((item) => (
            <SelectItem key={item.value} value={item.value}>
              {item.label}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  )
}

export function Numeric(props: {
  label: string
  value: number
  onChange: (v: number) => void
  min?: number
  max?: number
  step?: number
  disabled?: boolean
  compact?: boolean
}) {
  const id = useId()
  const min = props.min ?? 0
  const invalid =
    !Number.isFinite(props.value) ||
    props.value < min ||
    props.value > (props.max ?? 100)
  return (
    <Field data-invalid={invalid} className='min-w-0 gap-1.5'>
      {!props.compact && (
        <FieldLabel className='text-muted-foreground text-xs' htmlFor={id}>
          {props.label}
        </FieldLabel>
      )}
      <Input
        id={id}
        aria-label={props.compact ? props.label : undefined}
        type='number'
        inputMode='decimal'
        className='min-w-0 tabular-nums'
        aria-invalid={invalid}
        min={min}
        max={props.max ?? 100}
        step={props.step ?? 0.01}
        disabled={props.disabled}
        value={Number.isFinite(props.value) ? props.value : ''}
        onChange={(e) => props.onChange(e.currentTarget.valueAsNumber)}
      />
    </Field>
  )
}

export function State(props: { value?: string | null }) {
  const { word } = usePoolText()
  const v = props.value ?? ''
  let tone: 'default' | 'secondary' | 'warning' | 'destructive' | 'outline' =
    'outline'
  if (
    [
      'normal',
      'completed',
      'active',
      'healthy',
      'ready',
      'eligible',
      'settled',
    ].includes(v)
  ) {
    tone = 'default'
  }
  if (
    ['shadow', 'owner', 'primary', 'auto', 'reserve', 'reserve_only'].includes(
      v
    )
  ) {
    tone = 'secondary'
  }
  if (
    [
      'new',
      'once',
      'thin',
      'unknown',
      'relax',
      'target_shortfall',
      'partial',
      'queued',
      'reduced',
    ].includes(v)
  ) {
    tone = 'warning'
  }
  if (
    [
      'loss',
      'no_route',
      'failed',
      'pool_drain',
      'drain',
      'bad',
      'open',
      'technical_hold',
      'expired',
      'interrupted',
    ].includes(v)
  ) {
    tone = 'destructive'
  }
  return (
    <Badge
      variant={tone}
      className='h-auto min-h-5 max-w-full whitespace-normal'
    >
      {word(v)}
    </Badge>
  )
}

export function Block(props: {
  title: string
  description?: ReactNode
  actions?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <section
      className={cn(
        'bg-card flex min-w-0 flex-col gap-4 rounded-xl border p-4 sm:p-5',
        props.className
      )}
    >
      <header className='flex flex-wrap items-start justify-between gap-2'>
        <div className='flex min-w-0 flex-col gap-1'>
          <h3 className='text-sm font-semibold'>{props.title}</h3>
          {props.description && (
            <div className='text-muted-foreground text-xs leading-relaxed'>
              {props.description}
            </div>
          )}
        </div>
        {props.actions}
      </header>
      {props.children}
    </section>
  )
}

export function Pager(props: {
  page: number
  total: number
  size: number
  onChange: (n: number) => void
}) {
  const { t } = useTranslation()
  const { number } = usePoolText()
  const count = Math.ceil(props.total / props.size)
  if (count <= 1) return null
  return (
    <div className='flex items-center justify-end gap-3 text-xs'>
      <Button
        type='button'
        size='sm'
        variant='outline'
        disabled={props.page <= 0}
        onClick={() => props.onChange(props.page - 1)}
      >
        {t('Previous')}
      </Button>
      <span aria-live='polite'>
        {number(props.page + 1)} / {number(count)}
      </span>
      <Button
        type='button'
        size='sm'
        variant='outline'
        disabled={props.page + 1 >= count}
        onClick={() => props.onChange(props.page + 1)}
      >
        {t('Next')}
      </Button>
    </div>
  )
}
