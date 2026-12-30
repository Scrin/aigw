import { useCallback, useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { api, type ClientInput } from '../api/client'
import type {
  Amounts,
  AuditEntry,
  ClientLimits,
  ClientList,
  ClientRecord,
  ModelsPreview,
  ModelsView,
  SpendingWindow,
} from '../api/types'
import { ApiError } from '../api/client'
import { patternBackend } from '../components/ModelPatterns'
import { ErrorBox, Panel } from '../components/ui'
import { formatCount, formatFull, humanise } from '../lib/format'
import { limitsText, periodOf, spendingWindows } from '../lib/spending'
import { useLive } from '../store/live'

const input =
  'rounded border border-zinc-700 bg-zinc-950 px-2 py-1 text-sm text-zinc-100 focus:border-sky-500 focus:outline-none'
const button =
  'rounded border border-zinc-700 bg-zinc-800 px-2.5 py-1 text-sm text-zinc-200 hover:bg-zinc-700 disabled:opacity-40'
const primary = 'rounded bg-sky-600 px-3 py-1 text-sm text-white hover:bg-sky-500 disabled:opacity-40'
const danger = 'rounded bg-red-700 px-3 py-1 text-sm text-white hover:bg-red-600 disabled:opacity-40'

/** The clients as the UI's API shows them to this user, read again whenever the stream says they changed. */
export function useClientList(): { list?: ClientList; error?: unknown; reload: () => void } {
  const live = useLive((s) => s.clients)
  const [list, setList] = useState<ClientList>()
  const [error, setError] = useState<unknown>()
  const [tick, setTick] = useState(0)
  useEffect(() => {
    let gone = false
    api.clients().then(
      (l) => !gone && (setList(l), setError(undefined)),
      (e: unknown) => !gone && setError(e),
    )
    return () => {
      gone = true
    }
  }, [live, tick])
  return { list, error, reload: useCallback(() => setTick((t) => t + 1), []) }
}

/** Why a change didn't happen, announced to screen readers: aigw's answer says what to change. */
function ActionError({ error, what }: { error: unknown; what: string }) {
  let hint = ''
  if (error instanceof ApiError && error.status === 409) hint = 'The page shows the latest now: check it and try again.'
  if (error instanceof ApiError && error.status === 503) hint = 'Nothing changed: try again once the store is back.'
  return (
    <div role="alert" className="rounded border border-red-500/30 bg-red-500/10 px-3 py-2 text-sm text-red-200">
      <p className="font-medium">Couldn’t {what}.</p>
      <p className="mt-1 text-red-300/80">
        {error instanceof Error ? error.message : String(error)} {hint}
      </p>
    </div>
  )
}

function Field({ label, children, hint }: { label: string; children: ReactNode; hint?: ReactNode }) {
  return (
    <div className="grid gap-1 text-sm">
      <label className="grid gap-1">
        <span className="text-xs text-zinc-400">{label}</span>
        {children}
      </label>
      {hint && <span className="text-xs text-zinc-500">{hint}</span>}
    </div>
  )
}

/** A credential typed, generated, or given as its hash. The browser is told not to fill in (or offer to save) the
 * admin's own password here. */
export function CredentialField({
  kind,
  value,
  onChange,
  asHash,
  onAsHash,
}: {
  kind: 'token' | 'password'
  value: string
  onChange: (v: string) => void
  asHash: boolean
  onAsHash: (h: boolean) => void
}) {
  const [error, setError] = useState<unknown>()
  const [copied, setCopied] = useState(false)
  // Browsers give pages the clipboard only over HTTPS (or on localhost); elsewhere the field is there to copy by hand.
  const canCopy = typeof navigator !== 'undefined' && navigator.clipboard !== undefined && window.isSecureContext
  const change = (v: string) => {
    setCopied(false)
    onChange(v)
  }
  const label = asHash
    ? kind === 'token'
      ? 'Token hash (sha256:…, from aigw token)'
      : 'Password hash ($argon2id$…, from aigw hash)'
    : kind === 'token'
      ? 'Token'
      : 'Password'
  return (
    <div className="grid gap-1">
      <Field
        label={label}
        hint={
          asHash
            ? 'The secret never passes through the browser.'
            : 'Shown once: it can’t be read back after saving. Generate makes a strong one; a typed one is taken as it is, and aigw doesn’t throttle wrong guesses on the API.'
        }
      >
        <div className="flex gap-2">
          <input
            className={`${input} flex-1 font-mono`}
            type="text"
            name={`credential-${kind}`}
            autoComplete="new-password"
            spellCheck={false}
            value={value}
            onChange={(e) => change(e.target.value)}
            aria-label={label}
          />
          {!asHash && (
            <button
              type="button"
              className={button}
              onClick={() => api.generate(kind).then(change, setError)}
              aria-label={`Generate a ${kind}`}
            >
              Generate
            </button>
          )}
          {!asHash && canCopy && (
            <button
              type="button"
              className={button}
              disabled={!value}
              onClick={() =>
                navigator.clipboard.writeText(value).then(
                  () => setCopied(true),
                  () => setCopied(false),
                )
              }
              aria-label={`Copy the ${kind}`}
            >
              {copied ? 'Copied' : 'Copy'}
            </button>
          )}
        </div>
      </Field>
      <label className="flex items-center gap-2 text-xs text-zinc-400">
        <input type="checkbox" checked={asHash} onChange={(e) => onAsHash(e.target.checked)} />
        Give its hash instead
      </label>
      {error !== undefined && <ActionError error={error} what={`generate a ${kind}`} />}
    </div>
  )
}

/** A client's settings as a form edits them. */
interface Settings {
  description: string
  enabled: boolean
  every: boolean
  backends: string[]
  /** The model patterns, one a line. */
  include: string
  exclude: string
  maxBody: string
  forwardUsage: string
  seesCosts: string
  /** The spending limits as typed, by window and currency; empty is none. */
  spending: Record<SpendingWindow, Record<string, string>>
}

const typed = (a?: Amounts) => Object.fromEntries(Object.entries(a ?? {}).map(([c, n]) => [c, String(n)]))

const settingsOf = (c?: ClientRecord): Settings => ({
  description: c?.description ?? '',
  enabled: c?.enabled ?? true,
  every: !c?.backends,
  backends: c?.backends ?? [],
  include: (c?.models?.include ?? []).join('\n'),
  exclude: (c?.models?.exclude ?? []).join('\n'),
  maxBody: c?.max_request_body ? String(c.max_request_body) : '',
  forwardUsage: c?.forward_usage ?? '',
  seesCosts: c?.sees_costs === undefined ? '' : String(c.sees_costs),
  spending: {
    daily: typed(c?.limits?.spending?.daily),
    weekly: typed(c?.limits?.spending?.weekly),
    monthly: typed(c?.limits?.spending?.monthly),
  },
})

const lines = (text: string) =>
  text
    .split('\n')
    .map((l) => l.trim())
    .filter((l) => l !== '')

/** The model restriction the form's patterns say: null, every model, when there are none. */
const modelsOf = (s: Settings): ModelsView | null => {
  const include = lines(s.include)
  const exclude = lines(s.exclude)
  if (include.length === 0 && exclude.length === 0) return null
  return { ...(include.length > 0 && { include }), ...(exclude.length > 0 && { exclude }) }
}

/** The currencies a window has an amount in, as typed. */
const amountsIn = (s: Settings, w: SpendingWindow) => Object.entries(s.spending[w]).filter(([, v]) => v !== '')

/** The limits the form's amounts say: null, no limit, when there are none. */
const limitsOf = (s: Settings): ClientLimits | null => {
  const spending: ClientLimits['spending'] = {}
  for (const w of spendingWindows) {
    const amounts = amountsIn(s, w)
    if (amounts.length > 0) spending[w] = Object.fromEntries(amounts.map(([c, v]) => [c, Number(v)]))
  }
  return Object.keys(spending).length > 0 ? { spending } : null
}

const inputOf = (s: Settings): ClientInput => ({
  description: s.description,
  enabled: s.enabled,
  backends: s.every ? null : s.backends,
  models: modelsOf(s),
  max_request_body: s.maxBody ? Number(s.maxBody) : null,
  forward_usage: s.forwardUsage,
  sees_costs: s.seesCosts === '' ? null : s.seesCosts === 'true',
  limits: limitsOf(s),
})

/** What the spending limits' form needs to know of how the backends bill. */
type Billing = Pick<ClientList, 'currencies' | 'time_zone'>

const plural = (n: number, one: string, many: string) => `${formatCount(n)} ${n === 1 ? one : many}`

/** What a draft's restriction leaves the client, as aigw works it out from the backends' lists as they stand: so a
 * pattern that matches nothing, as a misspelt model's name does, shows before it's saved. Text only. */
function Preview({ preview, error }: { preview?: ModelsPreview; error?: unknown }) {
  if (error !== undefined) {
    // Not an alert: the admin didn't ask for anything; a save would say the same, as one.
    const refused = error instanceof ApiError && error.status === 400
    return (
      <p className={`text-xs ${refused ? 'text-amber-300' : 'text-zinc-500'}`}>
        {refused ? 'This wouldn’t save: ' : 'Couldn’t preview the models: '}
        {error instanceof Error ? error.message : String(error)}
      </p>
    )
  }
  if (!preview) return null
  const usable = preview.backends.filter((b) => b.may_use)
  const allowed = usable.reduce((n, b) => n + b.allowed, 0)
  const listed = usable.reduce((n, b) => n + b.listed, 0)
  const aliases = preview.visible.filter((v) => v.alias).length
  const cold = usable.filter((b) => !b.ready).map((b) => b.name)
  const forwarding = usable.filter((b) => b.forwards).map((b) => b.name)
  return (
    <div className="grid gap-1 text-xs text-zinc-400" aria-label="Models preview">
      <details>
        <summary className="cursor-pointer">
          Sees {formatCount(allowed)} of {plural(listed, 'listed model', 'listed models')}
          {aliases > 0 && `, and ${plural(aliases, 'alias', 'aliases')}`}
        </summary>
        <ul className="mt-1 columns-2 font-mono text-zinc-300">
          {preview.visible.map((v) => (
            <li key={v.id} className="truncate">
              {v.id}
              {v.alias && <span className="text-zinc-500"> (alias)</span>}
            </li>
          ))}
        </ul>
      </details>
      {cold.length > 0 && <p>Not counted, not discovered yet: {cold.join(', ')}.</p>}
      {forwarding.length > 0 && (
        <p>
          Not counted: names that {forwarding.join(', ')} forward{forwarding.length === 1 && 's'} without listing them.
        </p>
      )}
      {preview.patterns.map((p, i) => {
        const backend = patternBackend(p.pattern)
        let note = ''
        if (p.inactive) note = `inactive: the client may not use backend ${backend}`
        else if (p.matches === null) note = 'a backend it names hasn’t been discovered yet'
        else if (p.matches === 0)
          note = `matches no model the backends list now${p.forwards ? '; it may still match a name a backend forwards' : ''}`
        if (!note) return null
        return (
          <p key={`${p.list}/${i}`} className={p.matches === 0 && !p.inactive ? 'text-amber-300' : undefined}>
            <span className="font-mono">{p.pattern}</span> ({p.list}): {note}
          </p>
        )
      })}
    </div>
  )
}

/** The preview of the form's draft, asked for when the form opens, when a pattern field is left, and when the
 * backends change: never on each keystroke. Only the latest answer counts. */
function useModelsPreview(s: Settings) {
  const [preview, setPreview] = useState<ModelsPreview>()
  const [error, setError] = useState<unknown>()
  const latest = useRef(0)
  const refresh = useCallback((draft: Settings) => {
    const n = ++latest.current
    api.previewModels({ backends: draft.every ? null : draft.backends, models: modelsOf(draft) }).then(
      (p) => n === latest.current && (setPreview(p), setError(undefined)),
      (e: unknown) => n === latest.current && (setPreview(undefined), setError(e)),
    )
  }, [])
  const backendsKey = s.every ? '*' : s.backends.join('\n')
  // The draft as last rendered, for the effect below, which runs only when the backends change (and at first).
  const draft = useRef(s)
  useEffect(() => {
    draft.current = s
  })
  useEffect(() => refresh(draft.current), [backendsKey, refresh])
  return { preview, error, refresh }
}

/** The spending limits: for each window, an amount in each currency the backends bill in. */
function SpendingFields({ s, set, billing }: { s: Settings; set: (s: Settings) => void; billing?: Billing }) {
  const billed = billing?.currencies ?? {}
  // Those the client's limits have already too, so they can be taken away once no backend bills in them.
  const currencies = [
    ...new Set([...Object.keys(billed), ...spendingWindows.flatMap((w) => Object.keys(s.spending[w]))]),
  ].sort()
  const mayUse = (b: string) => s.every || s.backends.includes(b)
  const refused = spendingWindows.flatMap((w) => {
    const listed = amountsIn(s, w).map(([c]) => c)
    if (listed.length === 0) return []
    return Object.entries(billed)
      .filter(([c]) => !listed.includes(c))
      .map(([c, backends]) => ({ w, c, backends: backends.filter(mayUse) }))
      .filter(({ backends }) => backends.length > 0)
  })
  return (
    <fieldset className="grid gap-2 rounded border border-zinc-800 p-3 sm:col-span-2">
      <legend className="px-1 text-xs text-zinc-400">Spending limits</legend>
      {!billing?.currencies && (
        <p className="text-xs text-zinc-500">
          Limits need cost tracking, to know what a client spends: costs.enabled in the config file.
        </p>
      )}
      {currencies.length > 0 && (
        <>
          <table className="w-fit text-left text-sm">
            <thead className="text-xs text-zinc-400">
              <tr>
                <td />
                {currencies.map((c) => (
                  <th key={c} className="pr-3 pb-1 font-normal">
                    {c} <span className="text-zinc-500">{billed[c]?.join(', ') ?? 'no backend bills in it'}</span>
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {spendingWindows.map((w) => (
                <tr key={w}>
                  <th className="pr-3 text-xs font-normal text-zinc-400">a {periodOf[w]}</th>
                  {currencies.map((c) => (
                    <td key={c} className="pr-3 pb-1">
                      <input
                        className={`${input} w-32`}
                        type="number"
                        min="0"
                        step="any"
                        placeholder={amountsIn(s, w).length === 0 ? 'no limit' : 'none: refused'}
                        aria-label={`${humanise(w)} limit in ${c}`}
                        value={s.spending[w][c] ?? ''}
                        onChange={(e) =>
                          set({
                            ...s,
                            spending: { ...s.spending, [w]: { ...s.spending[w], [c]: e.target.value } },
                          })
                        }
                      />
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
          {refused.map(({ w, c, backends }) => (
            <p key={`${w}/${c}`} className="text-xs text-amber-300">
              The {w} limit has no amount in {c}: calls to {backends.length === 1 ? 'backend' : 'backends'}{' '}
              {backends.join(', ')} are refused, except to models priced at 0.
            </p>
          ))}
          <p className="text-xs text-zinc-500">
            The amounts in a row are one allowance: with 1 EUR and 1.2 USD, spending 0.5 EUR leaves 0.5 EUR or 0.6 USD.
            {billing?.time_zone &&
              ` Days begin at midnight, weeks on Monday and months on the 1st, in ${billing.time_zone}.`}
          </p>
        </>
      )}
    </fieldset>
  )
}

function SettingsFields({ s, set, billing }: { s: Settings; set: (s: Settings) => void; billing?: Billing }) {
  const backends = useLive((st) => st.backends).map((b) => b.name)
  const { preview, error, refresh } = useModelsPreview(s)
  const patterns = 'One <backend>/<model> pattern a line; globs allowed: ollama/gemma*, */llama*.'
  return (
    <div className="grid gap-3 sm:grid-cols-2">
      <Field label="Description">
        <input className={input} value={s.description} onChange={(e) => set({ ...s, description: e.target.value })} />
      </Field>
      <Field label="State">
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={s.enabled} onChange={(e) => set({ ...s, enabled: e.target.checked })} />
          Enabled (a disabled client’s credentials are refused)
        </label>
      </Field>
      <Field label="May use">
        <div className="flex flex-wrap gap-3 text-sm">
          <label className="flex items-center gap-1">
            <input type="checkbox" checked={s.every} onChange={(e) => set({ ...s, every: e.target.checked })} />
            every backend
          </label>
          {!s.every &&
            backends.map((b) => (
              <label key={b} className="flex items-center gap-1">
                <input
                  type="checkbox"
                  checked={s.backends.includes(b)}
                  onChange={(e) =>
                    set({ ...s, backends: e.target.checked ? [...s.backends, b] : s.backends.filter((x) => x !== b) })
                  }
                />
                {b}
              </label>
            ))}
        </div>
      </Field>
      <div className="grid gap-3 sm:col-span-2 sm:grid-cols-2">
        <Field label="Only these models (include)" hint={`${patterns} Empty: every model.`}>
          <textarea
            className={`${input} font-mono`}
            rows={3}
            spellCheck={false}
            aria-label="Only these models (include)"
            value={s.include}
            onChange={(e) => set({ ...s, include: e.target.value })}
            onBlur={() => refresh(s)}
          />
        </Field>
        <Field label="Never these models (exclude)" hint={`${patterns} A model left out answers as a missing one.`}>
          <textarea
            className={`${input} font-mono`}
            rows={3}
            spellCheck={false}
            aria-label="Never these models (exclude)"
            value={s.exclude}
            onChange={(e) => set({ ...s, exclude: e.target.value })}
            onBlur={() => refresh(s)}
          />
        </Field>
        <div className="sm:col-span-2">
          <Preview preview={preview} error={error} />
        </div>
      </div>
      <Field label="Max request body (bytes)" hint="Empty: server.max_request_body, which is also the most.">
        <input
          className={input}
          inputMode="numeric"
          value={s.maxBody}
          onChange={(e) => set({ ...s, maxBody: e.target.value })}
        />
      </Field>
      <Field label="Usage in streams">
        <select className={input} value={s.forwardUsage} onChange={(e) => set({ ...s, forwardUsage: e.target.value })}>
          <option value="">as configured</option>
          <option value="when_requested">when requested</option>
          <option value="always">always</option>
        </select>
      </Field>
      <Field label="Sees costs">
        <select className={input} value={s.seesCosts} onChange={(e) => set({ ...s, seesCosts: e.target.value })}>
          <option value="">as configured</option>
          <option value="true">yes</option>
          <option value="false">no</option>
        </select>
      </Field>
      <SpendingFields s={s} set={set} billing={billing} />
    </div>
  )
}

/** A form for a new client: its settings, and a token, a Basic username and password, or both. */
export function NewClient({ billing, onDone }: { billing?: Billing; onDone: () => void }) {
  const [name, setName] = useState('')
  const [s, set] = useState(settingsOf())
  const [token, setToken] = useState('')
  const [tokenHash, setTokenHash] = useState(false)
  const [label, setLabel] = useState('')
  const [user, setUser] = useState('')
  const [password, setPassword] = useState('')
  const [passwordHash, setPasswordHash] = useState(false)
  const [error, setError] = useState<unknown>()
  const [busy, setBusy] = useState(false)
  const submit = async (e: FormEvent) => {
    e.preventDefault()
    setBusy(true)
    setError(undefined)
    const c: ClientInput = { name, ...inputOf(s) }
    if (token) c.token = tokenHash ? { label, hash: token } : { label, token }
    if (user) c.basic = passwordHash ? { username: user, password_hash: password } : { username: user, password }
    try {
      await api.createClient(c)
      onDone()
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  return (
    <form onSubmit={(e) => void submit(e)} className="grid gap-4" aria-label="New client">
      <Field
        label="Name"
        hint="Letters, digits, '.', '_' or '-'. It can’t be changed later: it labels metrics and logs."
      >
        <input className={input} value={name} onChange={(e) => setName(e.target.value)} required />
      </Field>
      <SettingsFields s={s} set={set} billing={billing} />
      <fieldset className="grid gap-3 rounded border border-zinc-800 p-3">
        <legend className="px-1 text-xs text-zinc-400">A token, a Basic username and password, or both</legend>
        <Field label="Token label">
          <input className={input} value={label} onChange={(e) => setLabel(e.target.value)} />
        </Field>
        <CredentialField kind="token" value={token} onChange={setToken} asHash={tokenHash} onAsHash={setTokenHash} />
        <Field label="Basic username">
          <input className={input} value={user} autoComplete="off" onChange={(e) => setUser(e.target.value)} />
        </Field>
        {user && (
          <CredentialField
            kind="password"
            value={password}
            onChange={setPassword}
            asHash={passwordHash}
            onAsHash={setPasswordHash}
          />
        )}
      </fieldset>
      {error !== undefined && <ActionError error={error} what="create the client" />}
      <div>
        <button className={primary} disabled={busy || !name}>
          Create client
        </button>
      </div>
    </form>
  )
}

/** What an admin can do to a client made here: its settings, credentials, export and deletion. */
export function ManageClient({ c, billing, onDone }: { c: ClientRecord; billing?: Billing; onDone: () => void }) {
  const [s, set] = useState(settingsOf(c))
  const [error, setError] = useState<unknown>()
  const [token, setToken] = useState('')
  const [tokenHash, setTokenHash] = useState(false)
  const [label, setLabel] = useState('')
  const [user, setUser] = useState(c.basic_username ?? c.name)
  const [password, setPassword] = useState('')
  const [passwordHash, setPasswordHash] = useState(false)
  const [yaml, setYaml] = useState<string>()
  const [confirm, setConfirm] = useState('')
  const run = (f: () => Promise<unknown>) => {
    setError(undefined)
    f().then(onDone, setError)
  }
  return (
    <div className="grid gap-4">
      {c.why && (
        <p className="rounded border border-red-500/30 bg-red-500/10 px-3 py-2 text-sm text-red-200">
          Held back: {c.why}
        </p>
      )}
      <form
        onSubmit={(e) => {
          e.preventDefault()
          run(() => api.updateClient(c.name, { ...inputOf(s), revision: c.revision }))
        }}
        className="grid gap-3"
        aria-label={`Settings of ${c.name}`}
      >
        <SettingsFields s={s} set={set} billing={billing} />
        <div>
          <button className={primary}>Save</button>
        </div>
      </form>
      <div className="grid gap-2">
        <h3 className="text-xs font-semibold text-zinc-400 uppercase">Tokens</h3>
        {(c.tokens ?? []).length === 0 && <p className="text-sm text-zinc-500">None.</p>}
        <ul className="grid gap-1 text-sm">
          {(c.tokens ?? []).map((t) => (
            <li key={t.id} className="flex items-center gap-3">
              <span className="font-mono text-zinc-400">{t.id}</span>
              <span>{t.label}</span>
              <span className="text-zinc-500">
                {formatFull(t.created)} by {t.created_by}
              </span>
              <button className={button} onClick={() => run(() => api.revokeToken(c.name, t.id))}>
                Revoke
              </button>
            </li>
          ))}
        </ul>
        <form
          className="grid gap-2"
          aria-label={`New token of ${c.name}`}
          onSubmit={(e) => {
            e.preventDefault()
            run(() => api.addToken(c.name, tokenHash ? { label, hash: token } : { label, token }))
          }}
        >
          <Field label="Label">
            <input className={input} value={label} onChange={(e) => setLabel(e.target.value)} />
          </Field>
          <CredentialField kind="token" value={token} onChange={setToken} asHash={tokenHash} onAsHash={setTokenHash} />
          <div>
            <button className={button} disabled={!token}>
              Add token
            </button>
          </div>
        </form>
      </div>
      <div className="grid gap-2">
        <h3 className="text-xs font-semibold text-zinc-400 uppercase">Basic</h3>
        <p className="text-sm">
          {c.basic_username ? (
            <>
              Username <span className="font-mono">{c.basic_username}</span>{' '}
              <button className={button} onClick={() => run(() => api.removeBasic(c.name))}>
                Remove
              </button>
            </>
          ) : (
            <span className="text-zinc-500">None.</span>
          )}
        </p>
        <form
          className="grid gap-2"
          aria-label={`Basic credential of ${c.name}`}
          onSubmit={(e) => {
            e.preventDefault()
            run(() =>
              api.setBasic(
                c.name,
                passwordHash ? { username: user, password_hash: password } : { username: user, password },
              ),
            )
          }}
        >
          <Field label="Username">
            <input className={input} value={user} autoComplete="off" onChange={(e) => setUser(e.target.value)} />
          </Field>
          <CredentialField
            kind="password"
            value={password}
            onChange={setPassword}
            asHash={passwordHash}
            onAsHash={setPasswordHash}
          />
          <div>
            <button className={button} disabled={!user || !password}>
              {c.basic_username ? 'Replace password' : 'Set password'}
            </button>
          </div>
        </form>
      </div>
      <div className="grid gap-2">
        <h3 className="text-xs font-semibold text-zinc-400 uppercase">Move into the config file</h3>
        <div>
          <button className={button} onClick={() => api.exportClient(c.name).then(setYaml, setError)}>
            Export as YAML
          </button>
        </div>
        {yaml && (
          <>
            <p className="text-xs text-zinc-500">
              Paste it under clients: in the config file and restart: the file’s copy wins, and this one is held back
              until you delete it here.
            </p>
            <pre className="overflow-x-auto rounded bg-zinc-950 p-3 font-mono text-xs">{yaml}</pre>
          </>
        )}
      </div>
      <div className="grid gap-2">
        <h3 className="text-xs font-semibold text-red-300 uppercase">Delete</h3>
        <div className="flex items-center gap-2">
          <input
            className={input}
            placeholder={`type ${c.name} to delete it`}
            aria-label={`Type ${c.name} to delete it`}
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
          />
          <button
            className={danger}
            disabled={confirm !== c.name}
            onClick={() => run(() => api.deleteClient(c.name, c.revision ?? 0))}
          >
            Delete
          </button>
        </div>
      </div>
      {error !== undefined && <ActionError error={error} what={`change ${c.name}`} />}
    </div>
  )
}

const detailText = (a: AuditEntry) =>
  [
    a.detail.fields?.length ? `fields: ${a.detail.fields.join(', ')}` : '',
    a.detail.credential ? `${a.detail.credential}${a.detail.given ? ` (given as ${a.detail.given})` : ''}` : '',
    a.detail.token ? `token ${a.detail.token}` : '',
    a.detail.limits ? `limits: ${limitsText(a.detail.limits.old)} → ${limitsText(a.detail.limits.new)}` : '',
    a.detail.error ?? '',
  ]
    .filter(Boolean)
    .join('; ')

/** Who changed what, newest first, a page at a time. */
export function Audit() {
  const [entries, setEntries] = useState<AuditEntry[]>([])
  const [error, setError] = useState<unknown>()
  const [more, setMore] = useState(true)
  const live = useLive((s) => s.clients)
  useEffect(() => {
    api.audit().then((e) => {
      setEntries(e)
      setMore(e.length > 0)
    }, setError)
  }, [live])
  const older = () => {
    const last = entries[entries.length - 1]
    if (!last) return
    api.audit(last.id).then((e) => {
      setEntries((x) => [...x, ...e])
      setMore(e.length > 0)
    }, setError)
  }
  return (
    <Panel title="Changes to clients">
      {error !== undefined && <ErrorBox error={error} what="the audit" />}
      <table className="w-full text-left text-sm">
        <thead className="text-xs text-zinc-500">
          <tr>
            <th className="py-1 font-normal">When</th>
            <th className="font-normal">Who</th>
            <th className="font-normal">From</th>
            <th className="font-normal">Action</th>
            <th className="font-normal">Client</th>
            <th className="font-normal">Result</th>
            <th className="font-normal">Details</th>
          </tr>
        </thead>
        <tbody>
          {entries.map((a) => (
            <tr key={a.id} className="border-t border-zinc-800/70">
              <td className="py-1 whitespace-nowrap text-zinc-400">{formatFull(a.at)}</td>
              <td>
                {a.user} <span className="text-zinc-500">({a.via})</span>
              </td>
              <td className="font-mono text-xs">{a.client_address}</td>
              <td>{humanise(a.action)}</td>
              <td>{a.target}</td>
              <td className={a.result === 'ok' ? 'text-emerald-300' : 'text-amber-300'}>{humanise(a.result)}</td>
              <td className="text-zinc-400">{detailText(a)}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {entries.length === 0 && <p className="text-zinc-500">No changes yet.</p>}
      {more && entries.length > 0 && (
        <button className={`${button} mt-2`} onClick={older}>
          Older
        </button>
      )}
    </Panel>
  )
}

/** An admin's "reset totals and history", confirmed in a second step. */
export function ResetLive() {
  const [asked, setAsked] = useState(false)
  const [error, setError] = useState<unknown>()
  const [done, setDone] = useState(false)
  return (
    <Panel title="Totals and history">
      {!asked && (
        <button className={button} onClick={() => setAsked(true)}>
          Reset totals and history…
        </button>
      )}
      {asked && (
        <div className="flex flex-wrap items-center gap-3 text-sm">
          <span>
            This forgets every total, the history and the finished requests, here and in the store. Requests in flight
            carry on.
          </span>
          <button
            className={danger}
            onClick={() =>
              api.resetLive().then(
                () => (setDone(true), setAsked(false)),
                (e: unknown) => setError(e),
              )
            }
          >
            Reset
          </button>
          <button className={button} onClick={() => setAsked(false)}>
            Cancel
          </button>
        </div>
      )}
      {done && <p className="mt-2 text-sm text-zinc-400">Reset.</p>}
      {error !== undefined && <ActionError error={error} what="reset the totals" />}
    </Panel>
  )
}
