import { useState } from 'react'
import { formatClock } from '../lib/format'

// Measures over time, small: thin lines over faint areas from zero, the newest values in the legend, and the values
// at the pointer read out there instead while it hovers. Detective's chart, with more than one series.

export interface Series {
  name: string
  /** A CSS colour, from the chart roles in index.css. */
  color: string
  values: number[]
}

const w = 300
const h = 72

export function LineChart({
  title,
  times,
  series,
  format,
}: {
  title: string
  /** The points' times, in ms since the epoch, oldest first; every series has a value for each. */
  times: number[]
  series: Series[]
  format: (v: number) => string
}) {
  const [at, setAt] = useState<number>()
  if (times.length < 2) {
    return (
      <figure className="rounded-lg bg-zinc-900/60 p-3 ring-1 ring-zinc-800">
        <figcaption className="text-xs text-zinc-400">{title}</figcaption>
        <p className="mt-6 text-xs text-zinc-500">The chart fills in as time passes.</p>
      </figure>
    )
  }
  const t0 = times[0]!
  const t1 = times[times.length - 1]!
  const span = Math.max(t1 - t0, 1)
  const top = Math.max(0, ...series.flatMap((s) => s.values)) * 1.1 || 1
  const x = (t: number) => ((t - t0) / span) * w
  const y = (v: number) => h - 2 - (v / top) * (h - 6)
  const i = at ?? times.length - 1
  const label = series.map((s) => `${s.name} ${format(s.values[i] ?? 0)}`).join(', ')
  return (
    <figure className="rounded-lg bg-zinc-900/60 p-3 ring-1 ring-zinc-800">
      <figcaption className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1 text-xs">
        <span className="text-zinc-400">{title}</span>
        <span className="flex flex-wrap gap-x-3 font-mono tabular-nums">
          {series.map((s) => (
            <span key={s.name} className="text-zinc-200">
              <span className="mr-1 inline-block size-2 rounded-full" style={{ background: s.color }} />
              {s.name} {format(s.values[i] ?? 0)}
            </span>
          ))}
          <span className="text-zinc-500">{at !== undefined ? formatClock(times[i]!) : 'now'}</span>
        </span>
      </figcaption>
      <svg
        viewBox={`0 0 ${w} ${h}`}
        preserveAspectRatio="none"
        className="mt-2 h-20 w-full"
        role="img"
        aria-label={`${title}: ${label}`}
        onMouseMove={(e) => {
          const r = e.currentTarget.getBoundingClientRect()
          const t = t0 + ((e.clientX - r.left) / r.width) * span
          let best = 0
          for (let j = 1; j < times.length; j++) if (Math.abs(times[j]! - t) < Math.abs(times[best]! - t)) best = j
          setAt(best)
        }}
        onMouseLeave={() => setAt(undefined)}
      >
        <line x1={0} x2={w} y1={h - 2} y2={h - 2} stroke="var(--color-zinc-800)" vectorEffect="non-scaling-stroke" />
        {series.map((s) => {
          const line = s.values
            .map((v, j) => `${j ? 'L' : 'M'} ${x(times[j]!).toFixed(1)} ${y(v).toFixed(1)}`)
            .join(' ')
          return (
            <g key={s.name}>
              <path d={`${line} L ${w} ${h - 2} L 0 ${h - 2} Z`} fill={s.color} opacity={0.1} />
              <path d={line} fill="none" stroke={s.color} strokeWidth={1.5} vectorEffect="non-scaling-stroke" />
            </g>
          )
        })}
        {at !== undefined && (
          <line
            x1={x(times[at]!)}
            x2={x(times[at]!)}
            y1={0}
            y2={h}
            stroke="var(--color-zinc-500)"
            strokeDasharray="2 3"
            vectorEffect="non-scaling-stroke"
          />
        )}
      </svg>
      <div className="mt-1 flex justify-between text-[10px] text-zinc-600">
        <span>{formatClock(t0)}</span>
        <span>{formatClock(t1)}</span>
      </div>
    </figure>
  )
}
