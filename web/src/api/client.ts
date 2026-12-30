import type { AuditEntry, ClientLimits, ClientList, ClientRecord, ModelsPreview, ModelsView, Setting } from './types'

/** An API response that wasn't a success, with the server's own explanation. */
export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

/** Who is using the UI, and how aigw knows: a session from logging in, a header (a script), or none (an open UI). */
export interface Session {
  user: string
  role: string
  via: 'session' | 'header' | 'none'
}

// Paths are relative, so they resolve against the <base href> aigw writes into the page, wherever the UI is served.
async function request(path: string, init?: RequestInit): Promise<Response> {
  const res = await fetch(`api/${path}`, { ...init, headers: { Accept: 'application/json', ...init?.headers } })
  if (!res.ok) {
    const text = (await res.text()).trim()
    let message = text
    try {
      // Admin actions answer with {"error", "kind"}: the error says what to change.
      const j = JSON.parse(text) as { error?: string }
      if (typeof j.error === 'string') message = j.error
    } catch {
      // plain text
    }
    throw new ApiError(res.status, message || `${res.status} ${res.statusText}`)
  }
  return res
}

/** A change: JSON, as the UI's API takes nothing else. */
const write = (path: string, body: unknown, method = 'POST') =>
  request(path, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })

const json = async <T>(res: Promise<Response>): Promise<T> => (await (await res).json()) as T

const named = (name: string) => `clients/${encodeURIComponent(name)}`

/** A client as an admin sends it: a key left out leaves the field; null sets it back to its default. */
export interface ClientInput {
  name?: string
  description?: string
  enabled?: boolean
  backends?: string[] | null
  /** null: every model. */
  models?: ModelsView | null
  max_request_body?: number | null
  forward_usage?: string
  sees_costs?: boolean | null
  /** null: no limit. */
  limits?: ClientLimits | null
  revision?: number
  token?: TokenInput
  basic?: BasicInput
}

/** A token, or its hash from aigw token. */
export interface TokenInput {
  label?: string
  token?: string
  hash?: string
}

/** A Basic username and password, or the password's hash from aigw hash. */
export interface BasicInput {
  username: string
  password?: string
  password_hash?: string
}

export const api = {
  /** The session, or null when there's none: the page shows the login. */
  session: async (): Promise<Session | null> => {
    try {
      return (await (await request('session')).json()) as Session
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) return null
      throw e
    }
  },
  login: async (username: string, password: string): Promise<Session> =>
    (await (await write('login', { username, password })).json()) as Session,
  logout: async (): Promise<void> => {
    await write('logout', {})
  },
  /** The effective settings, as check-config prints them. */
  settings: async (): Promise<Setting[]> => (await (await request('settings')).json()) as Setting[],

  clients: () => json<ClientList>(request('clients')),
  createClient: (c: ClientInput) => json<ClientRecord>(write('clients', c)),
  updateClient: (name: string, c: ClientInput) => json<ClientRecord>(write(named(name), c, 'PATCH')),
  deleteClient: async (name: string, revision: number) => {
    await write(`${named(name)}?revision=${revision}`, {}, 'DELETE')
  },
  addToken: (name: string, t: TokenInput) => json<ClientRecord>(write(`${named(name)}/tokens`, t)),
  revokeToken: (name: string, id: string) =>
    json<ClientRecord>(write(`${named(name)}/tokens/${encodeURIComponent(id)}`, {}, 'DELETE')),
  setBasic: (name: string, b: BasicInput) => json<ClientRecord>(write(`${named(name)}/basic`, b, 'PUT')),
  removeBasic: (name: string) => json<ClientRecord>(write(`${named(name)}/basic`, {}, 'DELETE')),
  exportClient: async (name: string): Promise<string> =>
    (await json<{ yaml: string }>(request(`${named(name)}/export`))).yaml,
  /** What a draft restriction would leave a client: nothing is changed. */
  previewModels: (draft: { backends: string[] | null; models: ModelsView | null }) =>
    json<ModelsPreview>(write('clients/preview-models', draft)),
  /** A fresh token or password for a form: nothing of it is kept. */
  generate: async (kind: 'token' | 'password'): Promise<string> =>
    (await json<{ value: string }>(write('credentials/generate', { kind }))).value,
  audit: (before?: number) => json<AuditEntry[]>(request(before ? `audit?before=${before}` : 'audit')),
  resetLive: async () => {
    await write('live/reset', {})
  },
}
