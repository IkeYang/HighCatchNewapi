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
import { useState, useEffect } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'

import { Pick } from '../pools/Fields'

export function Playback({
  index,
  total,
  seek,
}: {
  index: number
  total: number
  seek: (index: number) => void
}) {
  const { t } = useTranslation()
  const [playing, play] = useState(false)
  const [speed, setSpeed] = useState('1')
  useEffect(() => {
    if (!playing) return
    const stop = () => {
      if (document.hidden) play(false)
    }
    document.addEventListener('visibilitychange', stop)
    const timer = window.setTimeout(
      () => {
        if (document.hidden || index + 1 >= total) {
          play(false)
          return
        }
        seek(index + 1)
        if (index + 2 >= total) play(false)
      },
      1200 / Number(speed)
    )
    return () => {
      window.clearTimeout(timer)
      document.removeEventListener('visibilitychange', stop)
    }
  }, [playing, speed, total, index, seek])
  return (
    <>
      <Button
        size='sm'
        disabled={total < 2}
        aria-pressed={playing}
        onClick={() => {
          if (!playing && index === total - 1) seek(0)
          play(!playing)
        }}
      >
        {playing ? t('Pause') : t('Play')}
      </Button>
      <Pick
        compact
        label={t('Speed')}
        value={speed}
        items={['1', '2', '4', '8'].map((value) => ({
          value,
          label: `${value}×`,
        }))}
        onChange={setSpeed}
      />
    </>
  )
}
