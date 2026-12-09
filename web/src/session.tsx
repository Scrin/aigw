import { createContext, useCallback, useContext, useEffect, useState, type ReactNode } from 'react'
import { api, type Session } from './api/client'
import LoginPage from './pages/LoginPage'
import { ErrorBox, Loading } from './components/ui'

interface SessionState {
  session: Session
  /** Ends the session and shows the login. */
  logout: () => Promise<void>
  /** Shows the login again, as when the server says the session has ended. */
  ended: () => void
}

const SessionContext = createContext<SessionState | null>(null)

/** Who is using the UI. Only inside SessionGate. */
export function useSession(): SessionState {
  const s = useContext(SessionContext)
  if (!s) throw new Error('useSession outside SessionGate')
  return s
}

/** Shows its children to someone logged in, and the login page to anyone else. */
export function SessionGate({ children }: { children: ReactNode }) {
  const [session, setSession] = useState<Session | null | undefined>(undefined)
  const [error, setError] = useState<unknown>(undefined)
  useEffect(() => {
    api.session().then(setSession, setError)
  }, [])
  const logout = useCallback(async () => {
    await api.logout()
    setSession(null)
  }, [])
  const ended = useCallback(() => setSession(null), [])
  if (error !== undefined) {
    return (
      <div className="mx-auto max-w-lg px-4">
        <ErrorBox error={error} what="your session" />
      </div>
    )
  }
  if (session === undefined) return <Loading what="aigw" />
  if (session === null) return <LoginPage onLogin={setSession} />
  return <SessionContext.Provider value={{ session, logout, ended }}>{children}</SessionContext.Provider>
}
