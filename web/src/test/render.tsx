import { render } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router'
import { vi } from 'vitest'
import { routes } from '../router'

export interface Call {
  url: string
  init?: RequestInit
}

/** Answers the UI's API requests: each path's answer from answers (a Response, or a body sent as JSON), else 404.
 * It records the requests. */
export function mockApi(answers: Record<string, unknown | (() => Response)>): Call[] {
  const calls: Call[] = []
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string, init?: RequestInit) => {
      calls.push({ url, init })
      const answer = answers[`${init?.method ?? 'GET'} ${url}`] ?? answers[url]
      if (answer === undefined) return new Response('no such thing', { status: 404 })
      if (typeof answer === 'function') return (answer as () => Response)()
      return Response.json(answer)
    }),
  )
  return calls
}

/** Renders the app at path, as the browser would. */
export function renderAt(path: string) {
  const router = createMemoryRouter(routes, { initialEntries: [path] })
  return render(<RouterProvider router={router} />)
}
