import type { ReactNode } from 'react'

/** One figure, large, with what it is and how it's measured. */
export default function Tile({ label, value, hint }: { label: string; value: ReactNode; hint?: string }) {
  return (
    <div className="rounded-lg bg-zinc-900/60 px-3 py-2.5 ring-1 ring-zinc-800" title={hint}>
      <div className="text-xs text-zinc-400">{label}</div>
      <div className="mt-1 font-mono text-lg text-zinc-50 tabular-nums">{value}</div>
      {hint && <div className="mt-0.5 truncate text-[11px] text-zinc-500">{hint}</div>}
    </div>
  )
}
