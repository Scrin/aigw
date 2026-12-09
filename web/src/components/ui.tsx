import type { ReactNode } from 'react'
import { ApiError } from '../api/client'

/** A titled block of the page. */
export function Panel({
  title,
  aside,
  children,
  className = '',
}: {
  title?: ReactNode
  aside?: ReactNode
  children: ReactNode
  className?: string
}) {
  return (
    <section className={`rounded-lg border border-zinc-800 bg-zinc-900/60 ${className}`}>
      {title && (
        <header className="flex items-center justify-between gap-3 border-b border-zinc-800 px-4 py-2">
          <h2 className="text-xs font-semibold tracking-wide text-zinc-400 uppercase">{title}</h2>
          {aside}
        </header>
      )}
      <div className="px-4 py-3">{children}</div>
    </section>
  )
}

export function Loading({ what }: { what: string }) {
  return (
    <div className="flex items-center gap-2 px-4 py-10 text-zinc-500">
      <span className="size-2 animate-pulse rounded-full bg-violet-400" />
      Loading {what}…
    </div>
  )
}

/** What failed and what to do about it, in the server's own words where it gave some. */
export function ErrorBox({ error, what }: { error: unknown; what: string }) {
  let hint = 'Check that aigw is running and reachable.'
  if (error instanceof ApiError && error.status === 403) {
    hint = 'aigw refused the request; its message says why.'
  }
  return (
    <div role="alert" className="my-6 rounded-lg border border-red-500/30 bg-red-500/10 px-4 py-3 text-red-200">
      <p className="font-medium">Couldn’t load {what}.</p>
      <p className="mt-1 text-red-300/80">
        {error instanceof Error ? error.message : String(error)} {hint}
      </p>
    </div>
  )
}
