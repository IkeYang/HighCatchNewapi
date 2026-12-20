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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { Alert, AlertDescription } from '@/components/ui/alert'
import { Label } from '@/components/ui/label'
import { Switch } from '@/components/ui/switch'

import { importQuarantineChannel } from '../api'

export function MoveToQuarantineDialog(props: { channelId: number; channelName: string; canManage: boolean; channelExists: boolean; onClose: () => void }) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [monitoring, setMonitoring] = useState(true)
  const mutation = useMutation({
    mutationFn: () => importQuarantineChannel(props.channelId, monitoring),
    meta: { errorToast: false },
    onSuccess: async () => {
      await Promise.all([client.invalidateQueries({ queryKey: ['scheduler'] }), client.invalidateQueries({ queryKey: ['channels'] }), client.invalidateQueries({ queryKey: ['quarantine'] })])
      toast.success(t('Channel moved to quarantine'))
      props.onClose()
    },
  })
  const disabled = !props.canManage || !props.channelExists
  return <ConfirmDialog open onOpenChange={(open) => { if (!open && !mutation.isPending) props.onClose() }} title={t('Move {{name}} to quarantine?', { name: props.channelName })} desc={t('New user requests stop immediately. The channel keeps its original configuration and ID. Only your approval can return it to production.')} confirmText={t('Move to quarantine')} disabled={disabled} isLoading={mutation.isPending} handleConfirm={() => { if (!disabled) mutation.mutate() }}>
    {mutation.isError && <Alert variant='destructive'><AlertDescription>{t('Could not move channel. Refresh its status and retry.')}</AlertDescription></Alert>}
    <div className='flex items-center justify-between gap-3 rounded-lg border p-3'><Label htmlFor='quarantine-import-monitoring'>{t('Start background monitoring')}</Label><Switch id='quarantine-import-monitoring' checked={monitoring} onCheckedChange={setMonitoring} disabled={disabled || mutation.isPending} /></div>
    <p className='text-muted-foreground text-xs'>{t('Monitoring is independent of admission. Turning it on never sends customer traffic.')}</p>
  </ConfirmDialog>
}
