import type { Setting } from './types'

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
    throw new ApiError(res.status, text || `${res.status} ${res.statusText}`)
  }
  return res
}

/** A change: JSON, as the UI's API takes nothing else. */
const write = (path: string, body: unknown) =>
  request(path, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })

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
}
