import { screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { FakeEventSource, installEventSource } from '../test/eventsource'
import { mockApi, renderAt } from '../test/render'

const alice = { user: 'alice', role: 'viewer', via: 'session' }
const unauthorised = () => new Response('log in first', { status: 401 })

describe('logging in', () => {
  beforeEach(installEventSource)

  it('shows the login without a session, and the UI after it', async () => {
    const calls = mockApi({ 'GET api/session': unauthorised, 'POST api/login': alice })
    renderAt('/')
    await userEvent.type(await screen.findByLabelText('Username'), 'alice')
    await userEvent.type(screen.getByLabelText('Password'), 'pw-alice')
    await userEvent.click(screen.getByRole('button', { name: 'Log in' }))
    expect(await screen.findByRole('button', { name: 'Log out' })).toBeInTheDocument()
    expect(screen.getByText('alice')).toBeInTheDocument()
    await vi.waitFor(() => expect(FakeEventSource.last.url).toBe('api/stream'))
    const login = calls.find((c) => c.url === 'api/login')
    expect(login?.init?.method).toBe('POST')
    expect(new Headers(login?.init?.headers).get('Content-Type')).toBe('application/json')
    expect(JSON.parse(String(login?.init?.body))).toEqual({ username: 'alice', password: 'pw-alice' })
  })

  it('says so when the password is wrong', async () => {
    mockApi({ 'GET api/session': unauthorised, 'POST api/login': () => new Response('wrong', { status: 401 }) })
    renderAt('/')
    await userEvent.type(await screen.findByLabelText('Username'), 'alice')
    await userEvent.type(screen.getByLabelText('Password'), 'nope')
    await userEvent.click(screen.getByRole('button', { name: 'Log in' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Wrong username or password.')
  })

  it('logs out', async () => {
    const calls = mockApi({ 'GET api/session': alice, 'POST api/logout': () => new Response(null, { status: 204 }) })
    renderAt('/')
    await userEvent.click(await screen.findByRole('button', { name: 'Log out' }))
    expect(await screen.findByLabelText('Username')).toBeInTheDocument()
    expect(calls.some((c) => c.url === 'api/logout' && c.init?.method === 'POST')).toBe(true)
  })

  it('needs no login when the UI is open', async () => {
    mockApi({ 'GET api/session': { user: '', role: 'viewer', via: 'none' } })
    renderAt('/')
    expect(await screen.findByText('Open to everyone')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Log out' })).not.toBeInTheDocument()
  })

  it('shows what failed when aigw is unreachable', async () => {
    mockApi({ 'GET api/session': () => new Response('bad gateway', { status: 502 }) })
    renderAt('/')
    expect(await screen.findByRole('alert')).toHaveTextContent('bad gateway')
  })
})
