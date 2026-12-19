import { Fragment } from 'react'
import type { ModelsView } from '../api/types'

/** A pattern's backend part, before its first '/'. */
export const patternBackend = (p: string) => p.split('/', 1)[0] ?? ''

/** Whether a pattern can't apply while the client may not use the backend it names: its backend part is a name, not
 * a glob, outside the client's backends (null: every one). It applies again once the backend is allowed. */
export const inactivePattern = (p: string, backends: string[] | null) => {
  const b = patternBackend(p)
  return !/[*?[\\]/.test(b) && backends !== null && !backends.includes(b)
}

function Patterns({ patterns, backends }: { patterns: string[]; backends: string[] | null }) {
  return (
    <>
      {patterns.map((p, i) => (
        <Fragment key={p}>
          {i > 0 && ', '}
          {inactivePattern(p, backends) ? (
            <s
              className="font-mono text-zinc-500"
              title={`inactive: the client may not use backend ${patternBackend(p)}`}
              aria-label={`${p} (inactive)`}
            >
              {p}
            </s>
          ) : (
            <span className="font-mono">{p}</span>
          )}
        </Fragment>
      ))}
    </>
  )
}

/** A client's model restriction, as text only: "only" its include patterns, "never" its exclude ones. A pattern for a
 * backend the client may not use is struck through, as inactive. */
export function ModelPatterns({ models, backends }: { models?: ModelsView | null; backends: string[] | null }) {
  const include = models?.include ?? []
  const exclude = models?.exclude ?? []
  if (include.length === 0 && exclude.length === 0) return <span className="text-zinc-500">every model</span>
  return (
    <div className="grid gap-0.5">
      {include.length > 0 && (
        <div>
          <span className="text-zinc-500">only </span>
          <Patterns patterns={include} backends={backends} />
        </div>
      )}
      {exclude.length > 0 && (
        <div>
          <span className="text-zinc-500">never </span>
          <Patterns patterns={exclude} backends={backends} />
        </div>
      )}
    </div>
  )
}
