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
import type { ReactNode } from 'react'

import {
  StaticDataTable,
  type StaticDataTableColumn,
} from '@/components/data-table'

type Props<T> = {
  layout: 'monitor' | 'comparison' | 'ledger'
  data: T[]
  columns: StaticDataTableColumn<T>[]
  emptyContent?: ReactNode
  getRowKey: (row: T, index: number) => string
  getRowClassName?: (row: T, index: number) => string | undefined
}

// Keep one semantic table and one set of accessible actions at every width.
// Compact rows reuse the column headings beside their values.
export function QualityTable<T>({ layout, columns, ...props }: Props<T>) {
  return (
    <StaticDataTable
      {...props}
      className='@container'
      tableClassName={`quality-table quality-${layout}`}
      columns={columns.map((column) => ({
        ...column,
        cell: (row: T, index: number) => (
          <>
            <span
              aria-hidden='true'
              className='quality-label text-muted-foreground'
            >
              {column.header}
            </span>
            {column.cell?.(row, index)}
          </>
        ),
      }))}
    />
  )
}
