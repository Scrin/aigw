import type { RequestView } from '../api/types'
import { humanise } from '../lib/format'

const tone = {
  good: 'bg-emerald-500/10 text-emerald-300 ring-emerald-500/30',
  live: 'bg-sky-500/10 text-sky-300 ring-sky-500/30',
  wait: 'bg-amber-500/10 text-amber-300 ring-amber-500/30',
  bad: 'bg-red-500/10 text-red-300 ring-red-500/30',
  dim: 'bg-zinc-500/10 text-zinc-400 ring-zinc-500/30',
}

export function Badge({ kind, children, title }: { kind: keyof typeof tone; children: string; title?: string }) {
  return (
    <span
      title={title}
      className={`inline-block rounded px-1.5 py-px text-xs whitespace-nowrap ring-1 ring-inset ${tone[kind]}`}
    >
      {children}
    </span>
  )
}

const phaseLabel: Record<string, string> = {
  routing: 'routing',
  upstream: 'waiting',
  retry_wait: 'retrying',
  streaming: 'streaming',
  receiving: 'receiving',
}

/** Where a request stands: its phase while in flight, its outcome or refusal once ended. */
export function RequestBadge({ v }: { v: RequestView }) {
  switch (v.phase) {
    case 'done':
      return v.outcome === 'ok' ? (
        <Badge kind="good">ok</Badge>
      ) : (
        <Badge kind="bad" title={v.error_type}>
          {humanise(v.outcome ?? 'failed')}
        </Badge>
      )
    case 'rejected':
      return (
        <Badge kind="dim" title="refused before reaching a backend">
          {humanise(v.outcome ?? 'refused')}
        </Badge>
      )
    case 'retry_wait':
      return <Badge kind="wait">{`retrying (${v.attempts})`}</Badge>
    case 'upstream':
      return <Badge kind="wait">{v.attempts > 1 ? `waiting (attempt ${v.attempts})` : 'waiting'}</Badge>
    default:
      return <Badge kind="live">{phaseLabel[v.phase] ?? v.phase}</Badge>
  }
}

/** A coloured dot and a word, for a backend's or an alias's state. */
export function StateDot({ ok, label, warn }: { ok: boolean; label: string; warn?: boolean }) {
  const colour = ok ? 'bg-[var(--status-good)]' : warn ? 'bg-[var(--status-warning)]' : 'bg-[var(--status-critical)]'
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap">
      <span className={`size-2 rounded-full ${colour}`} aria-hidden />
      {label}
    </span>
  )
}
