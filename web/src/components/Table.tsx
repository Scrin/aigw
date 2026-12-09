import type { ReactNode } from 'react'

/** A plain table: a header row, then rows; numbers right-aligned by their column's flag. */
export function Table({
  head,
  right = [],
  children,
}: {
  head: string[]
  /** The columns, by index, whose cells are numbers. */
  right?: number[]
  children: ReactNode
}) {
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-left text-sm">
        <thead className="text-xs text-zinc-500">
          <tr>
            {head.map((h, i) => (
              <th
                key={h}
                className={`pr-3 pb-1 font-normal whitespace-nowrap ${right.includes(i) ? 'text-right' : ''}`}
              >
                {h}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>{children}</tbody>
      </table>
    </div>
  )
}

export const td = 'border-t border-zinc-800/70 py-1.5 pr-3'
export const num = `${td} text-right font-mono tabular-nums`
