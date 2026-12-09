import { useState, type FormEvent } from 'react'
import { api, ApiError, type Session } from '../api/client'
import Logo from '../components/Logo'

export default function LoginPage({ onLogin }: { onLogin: (s: Session) => void }) {
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  async function submit(e: FormEvent) {
    e.preventDefault()
    setBusy(true)
    setError('')
    try {
      onLogin(await api.login(username, password))
    } catch (err) {
      setError(
        err instanceof ApiError && err.status === 401
          ? 'Wrong username or password.'
          : err instanceof Error
            ? err.message
            : String(err),
      )
      setBusy(false)
    }
  }

  const input =
    'w-full rounded-md border border-zinc-700 bg-zinc-900 px-3 py-2 text-zinc-100 placeholder:text-zinc-600 focus:border-violet-400'
  return (
    <div className="flex min-h-screen items-center justify-center px-4">
      <form onSubmit={submit} className="w-full max-w-sm rounded-lg border border-zinc-800 bg-zinc-900/60 p-6">
        <h1 className="mb-5 flex items-center gap-2 text-lg font-semibold text-zinc-50">
          <Logo className="size-6" />
          aigw
        </h1>
        <label className="mb-3 block">
          <span className="mb-1 block text-xs text-zinc-400">Username</span>
          <input
            className={input}
            autoComplete="username"
            autoFocus
            required
            value={username}
            onChange={(e) => setUsername(e.target.value)}
          />
        </label>
        <label className="mb-4 block">
          <span className="mb-1 block text-xs text-zinc-400">Password</span>
          <input
            className={input}
            type="password"
            autoComplete="current-password"
            required
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        </label>
        {error && (
          <p role="alert" className="mb-3 text-sm text-red-300">
            {error}
          </p>
        )}
        <button
          type="submit"
          disabled={busy}
          className="w-full rounded-md bg-violet-500 px-3 py-2 font-medium text-white hover:bg-violet-400 disabled:opacity-60"
        >
          {busy ? 'Logging in…' : 'Log in'}
        </button>
      </form>
    </div>
  )
}
