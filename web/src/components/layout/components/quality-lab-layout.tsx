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
import { Navigate, Outlet, useLocation } from '@tanstack/react-router'
import { LogOut, ShieldCheck } from 'lucide-react'
import { useState, type ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { LanguageSwitcher } from '@/components/language-switcher'
import { SignOutDialog } from '@/components/sign-out-dialog'
import { SkipToMain } from '@/components/skip-to-main'
import { ThemeSwitch } from '@/components/theme-switch'
import { Button } from '@/components/ui/button'

import { SystemBrand } from './system-brand'

export function QualityLabLayout(props: {
  version?: string
  children?: ReactNode
}) {
  const { t } = useTranslation()
  const [logout, setLogout] = useState(false)
  const path = useLocation({ select: (location) => location.pathname })
  if (!path.startsWith('/pools/')) {
    return (
      <Navigate
        to='/pools/$pool'
        params={{ pool: 'F' }}
        search={{ tab: 'quality' }}
        replace
      />
    )
  }
  return (
    <div className='quality-lab bg-muted/40 min-h-svh'>
      <SkipToMain />
      <header className='bg-card border-b'>
        <div className='mx-auto flex h-15 max-w-[1592px] items-center gap-2 px-3 sm:px-6'>
          <SystemBrand variant='inline' />
          <span className='text-muted-foreground hidden text-sm sm:inline'>
            /
          </span>
          <span className='hidden text-sm font-medium sm:inline'>
            {t('Scheduling workbench')}
          </span>
          <span className='ms-1 flex min-w-0 items-center gap-1.5 rounded-md bg-teal-600/10 px-2 py-1 text-xs font-medium text-teal-800 dark:text-teal-300'>
            <ShieldCheck aria-hidden='true' className='size-3.5 shrink-0' />
            <span className='truncate'>{t('Isolated lab')}</span>
          </span>
          <div className='ms-auto flex items-center gap-0.5 sm:gap-2'>
            <span className='text-muted-foreground hidden font-mono text-xs lg:me-3 lg:inline'>
              {props.version}
            </span>
            <LanguageSwitcher browserOnly />
            <ThemeSwitch />
            <Button
              size='icon'
              variant='ghost'
              aria-label={t('Sign out')}
              onClick={() => setLogout(true)}
            >
              <LogOut aria-hidden='true' />
            </Button>
          </div>
        </div>
      </header>
      <main
        id='content'
        className='mx-auto w-full max-w-[1592px] px-3 py-5 sm:px-6 sm:py-6'
      >
        {props.children ?? <Outlet />}
      </main>
      <SignOutDialog open={logout} onOpenChange={setLogout} />
    </div>
  )
}
