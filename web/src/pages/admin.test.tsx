import { screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import type { ClientList } from '../api/types'
import { FakeEventSource, installEventSource } from '../test/eventsource'
import { fixtures } from '../test/fixtures'
import { mockApi, renderAt, type Call } from '../test/render'

const ada = { user: 'ada', role: 'admin', via: 'session' }
const vera = { user: 'vera', role: 'viewer', via: 'session' }

const list: ClientList = {
  editable: true,
  admin: true,
  clients: [
    { name: 'agent', source: 'file', enabled: true, backends: null, capture_content: 'inherit' },
    {
      name: 'ci',
      source: 'store',
      enabled: false,
      description: 'the CI pipeline',
      backends: ['ollama'],
      revision: 3,
      tokens: [{ id: 'tok1', label: 'pipeline', created: '2026-12-09T10:00:00Z', created_by: 'ada' }],
      basic_username: 'ci',
    },
    {
      name: 'old',
      source: 'store',
      enabled: true,
      backends: null,
      held_back: 'invalid',
      why: 'backends[0]: no backend is named "gone"',
      revision: 1,
    },
  ],
}

async function live(path: string, session: object, answers: Record<string, unknown> = {}): Promise<Call[]> {
  const calls = mockApi({ 'GET api/session': session, 'GET api/clients': list, 'GET api/audit': [], ...answers })
  renderAt(path)
  await screen.findByRole('button', { name: 'Log out' })
  await vi.waitFor(() => FakeEventSource.last)
  FakeEventSource.last.emit('snapshot', fixtures.snapshot)
  FakeEventSource.last.emit('clients', { ...fixtures.clients, seq: fixtures.snapshot.seq + 1 })
  return calls
}

const body = (calls: Call[], method: string, url: string) =>
  JSON.parse(String(calls.find((c) => c.url === url && c.init?.method === method)?.init?.body)) as Record<
    string,
    unknown
  >

describe('managing clients', () => {
  beforeEach(installEventSource)

  it('an admin makes a client with a generated token', async () => {
    const calls = await live('/clients', ada, {
      'POST api/credentials/generate': { kind: 'token', value: 'aigw_generated' },
      'POST api/clients': { ...list.clients[1], name: 'new' },
    })
    await userEvent.click(await screen.findByRole('button', { name: 'New client' }))
    const form = screen.getByRole('form', { name: 'New client' })
    await userEvent.type(within(form).getByRole('textbox', { name: 'Name' }), 'new')
    await userEvent.click(within(form).getByRole('button', { name: 'Generate a token' }))
    const token = within(form).getByRole('textbox', { name: 'Token' })
    await vi.waitFor(() => expect(token).toHaveValue('aigw_generated'))
    expect(token).toHaveAttribute('autocomplete', 'new-password')
    await userEvent.click(within(form).getByRole('button', { name: 'Create client' }))
    await vi.waitFor(() => expect(calls.some((c) => c.init?.method === 'POST' && c.url === 'api/clients')).toBe(true))
    const sent = body(calls, 'POST', 'api/clients')
    expect(sent.name).toBe('new')
    expect(sent.token).toEqual({ label: '', token: 'aigw_generated' })
    expect(sent.backends).toBeNull()
  })

  it('says why a change was refused, in aigw’s words', async () => {
    await live('/clients', ada, {
      'POST api/clients': () =>
        Response.json(
          { error: 'name: "agent" is taken by a client in the config file', kind: 'conflict' },
          { status: 409 },
        ),
    })
    await userEvent.click(await screen.findByRole('button', { name: 'New client' }))
    const form = screen.getByRole('form', { name: 'New client' })
    await userEvent.type(within(form).getByRole('textbox', { name: 'Name' }), 'agent')
    await userEvent.type(within(form).getByRole('textbox', { name: 'Token' }), 'aigw_typed')
    await userEvent.click(within(form).getByRole('button', { name: 'Create client' }))
    const alert = await within(form).findByRole('alert')
    expect(alert).toHaveTextContent('Couldn’t create the client.')
    expect(alert).toHaveTextContent('name: "agent" is taken by a client in the config file')
  })

  it('shows where each client comes from, and why one is held back', async () => {
    await live('/clients', ada)
    const ci = (await screen.findByText('the CI pipeline')).closest('tr')!
    expect(within(ci).getByText('web UI')).toBeInTheDocument()
    expect(within(ci).getByText('disabled')).toBeInTheDocument()
    const old = screen.getByText('old').closest('tr')!
    await vi.waitFor(() =>
      expect(within(old).getByText('held back: invalid')).toHaveAttribute('title', list.clients[2]!.why),
    )
    expect(screen.getAllByText('config file').length).toBeGreaterThan(0)
  })

  it('an admin revokes a token, and deletes a client only once its name is typed', async () => {
    const calls = await live('/clients', ada, {
      'DELETE api/clients/ci/tokens/tok1': list.clients[1],
      'DELETE api/clients/ci?revision=3': () => new Response(null, { status: 204 }),
    })
    const ci = (await screen.findByText('the CI pipeline')).closest('tr')!
    await userEvent.click(await within(ci).findByRole('button', { name: 'Manage' }))
    await userEvent.click(screen.getByRole('button', { name: 'Revoke' }))
    await vi.waitFor(() => expect(calls.some((c) => c.url === 'api/clients/ci/tokens/tok1')).toBe(true))
    const del = screen.getByRole('button', { name: 'Delete' })
    expect(del).toBeDisabled()
    await userEvent.type(screen.getByRole('textbox', { name: 'Type ci to delete it' }), 'ci')
    await userEvent.click(del)
    await vi.waitFor(() =>
      expect(calls.some((c) => c.url === 'api/clients/ci?revision=3' && c.init?.method === 'DELETE')).toBe(true),
    )
  })

  it('shows the audit to admins', async () => {
    await live('/clients', ada, {
      'GET api/audit': [
        {
          id: 2,
          at: '2026-12-09T10:01:00Z',
          user: 'ada',
          via: 'session',
          client_address: '192.0.2.1',
          action: 'token_add',
          target: 'ci',
          result: 'ok',
          detail: { credential: 'token', given: 'value', token: 'tok2' },
        },
      ],
    })
    const audit = (await screen.findByRole('heading', { name: 'Changes to clients' })).closest('section')!
    expect(await within(audit).findByText('token (given as value); token tok2')).toBeInTheDocument()
  })

  it('a viewer sees the clients, and no way to change them', async () => {
    await live('/clients', vera, { 'GET api/clients': { ...list, admin: false } })
    expect(await screen.findByText('the CI pipeline')).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'New client' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Manage' })).not.toBeInTheDocument()
    expect(screen.queryByRole('heading', { name: 'Changes to clients' })).not.toBeInTheDocument()
  })

  it('an admin resets the totals, in two steps', async () => {
    const calls = await live('/status', ada, { 'POST api/live/reset': () => new Response(null, { status: 204 }) })
    await userEvent.click(await screen.findByRole('button', { name: 'Reset totals and history…' }))
    await userEvent.click(screen.getByRole('button', { name: 'Reset' }))
    await vi.waitFor(() =>
      expect(calls.some((c) => c.url === 'api/live/reset' && c.init?.method === 'POST')).toBe(true),
    )
  })

  it('a viewer gets no reset', async () => {
    await live('/status', vera)
    expect(screen.queryByRole('button', { name: 'Reset totals and history…' })).not.toBeInTheDocument()
  })
})
