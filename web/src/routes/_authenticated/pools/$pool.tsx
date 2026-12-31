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
import {
  createFileRoute,
  lazyRouteComponent,
  redirect,
} from '@tanstack/react-router'

import { poolIds } from '@/features/scheduler/pools/types'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

export const Route = createFileRoute('/_authenticated/pools/$pool')({
  validateSearch: (
    search: Record<string, unknown>
  ): {
    tab?: 'inputs' | 'replay' | 'allocation' | 'quality' | 'monitor' | 'records'
    model?: string
    channel?: number
  } => ({
    channel:
      typeof search.channel === 'number' &&
      Number.isSafeInteger(search.channel) &&
      search.channel > 0
        ? search.channel
        : undefined,
    model:
      typeof search.model === 'string' && search.model.length <= 128
        ? search.model
        : undefined,
    tab:
      search.tab === 'monitor' ||
      search.tab === 'records' ||
      search.tab === 'inputs' ||
      search.tab === 'replay' ||
      search.tab === 'quality' ||
      search.tab === 'allocation'
        ? search.tab
        : undefined,
  }),
  beforeLoad: ({ params }) => {
    const user = useAuthStore.getState().auth.user
    if (
      !user ||
      user.role < ROLE.ADMIN ||
      !hasPermission(
        user,
        ADMIN_PERMISSION_RESOURCES.CHANNEL,
        ADMIN_PERMISSION_ACTIONS.READ
      )
    ) {
      throw redirect({ to: '/403' })
    }
    if (!poolIds.some((id) => id === params.pool)) {
      throw redirect({ to: '/scheduler' })
    }
  },
  component: lazyRouteComponent(
    () => import('@/features/scheduler/source'),
    'SourceGroup'
  ),
})
