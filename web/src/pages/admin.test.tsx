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

  it('an admin restricts a new client to some models, with a preview of what that leaves', async () => {
    const preview = {
      visible: [{ id: 'chat', alias: true }, { id: 'ollama/gemma4:e2b' }],
      backends: [
        { name: 'ollama', may_use: true, ready: true, forwards: false, listed: 2, allowed: 1 },
        { name: 'vllm', may_use: true, ready: true, forwards: true, listed: 0, allowed: 0 },
      ],
      patterns: [{ list: 'exclude', pattern: 'ollama/bge-m3:56', matches: 0 }],
    }
    const calls = await live('/clients', ada, {
      'POST api/clients/preview-models': preview,
      'POST api/clients': { ...list.clients[1], name: 'new' },
    })
    const previews = () => calls.filter((c) => c.url === 'api/clients/preview-models')
    await userEvent.click(await screen.findByRole('button', { name: 'New client' }))
    const form = screen.getByRole('form', { name: 'New client' })
    await vi.waitFor(() => expect(previews()).toHaveLength(1)) // when the form opens
    await userEvent.type(within(form).getByRole('textbox', { name: 'Name' }), 'new')
    const exclude = within(form).getByRole('textbox', { name: 'Never these models (exclude)' })
    await userEvent.type(exclude, '  ollama/bge-m3:56 \n\n')
    expect(previews()).toHaveLength(1) // not on each keystroke
    await userEvent.tab() // leaving the field asks
    await vi.waitFor(() => expect(previews()).toHaveLength(2))
    expect(JSON.parse(String(previews()[1]!.init?.body))).toEqual({
      backends: null,
      models: { exclude: ['ollama/bge-m3:56'] },
    })
    const shown = within(form).getByLabelText('Models preview')
    await vi.waitFor(() => expect(shown).toHaveTextContent('Sees 1 of 2 listed models, and 1 alias'))
    expect(shown).toHaveTextContent('ollama/bge-m3:56 (exclude): matches no model the backends list now')
    expect(shown).toHaveTextContent('Not counted: names that vllm forwards without listing them.')
    // Changing the backends asks again.
    await userEvent.click(within(form).getByRole('checkbox', { name: /every backend/ }))
    await vi.waitFor(() => expect(previews()).toHaveLength(3))
    await userEvent.type(within(form).getByRole('textbox', { name: 'Token' }), 'aigw_typed')
    await userEvent.click(within(form).getByRole('checkbox', { name: /every backend/ }))
    await userEvent.click(within(form).getByRole('button', { name: 'Create client' }))
    await vi.waitFor(() => expect(calls.some((c) => c.init?.method === 'POST' && c.url === 'api/clients')).toBe(true))
    expect(body(calls, 'POST', 'api/clients').models).toEqual({ exclude: ['ollama/bge-m3:56'] })
  })

  it('a draft a save would refuse says so, quietly', async () => {
    await live('/clients', ada, {
      'POST api/clients/preview-models': () =>
        Response.json({ error: 'models.exclude[0]: no backend is named "olama"', kind: 'invalid' }, { status: 400 }),
    })
    await userEvent.click(await screen.findByRole('button', { name: 'New client' }))
    const form = screen.getByRole('form', { name: 'New client' })
    expect(
      await within(form).findByText('This wouldn’t save: models.exclude[0]: no backend is named "olama"'),
    ).toBeInTheDocument()
    expect(within(form).queryByRole('alert')).not.toBeInTheDocument()
  })

  it("an admin changes a client's models", async () => {
    const ci = { ...list.clients[1]!, models: { include: ['ollama/gemma*'], exclude: ['vllm/x'] } }
    const calls = await live('/clients', ada, {
      'GET api/clients': { ...list, clients: [list.clients[0]!, ci, list.clients[2]!] },
      'POST api/clients/preview-models': {
        visible: [],
        backends: [],
        patterns: [
          { list: 'include', pattern: 'ollama/gemma*', matches: 1 },
          { list: 'exclude', pattern: 'vllm/x', matches: 1, inactive: true },
        ],
      },
      'PATCH api/clients/ci': ci,
    })
    const row = (await screen.findByText('the CI pipeline')).closest('tr')!
    await userEvent.click(await within(row).findByRole('button', { name: 'Manage' }))
    const form = screen.getByRole('form', { name: 'Settings of ci' })
    const include = within(form).getByRole('textbox', { name: 'Only these models (include)' })
    expect(include).toHaveValue('ollama/gemma*')
    expect(within(form).getByRole('textbox', { name: 'Never these models (exclude)' })).toHaveValue('vllm/x')
    expect(
      await within(form).findByText(/\(exclude\): inactive: the client may not use backend vllm/),
    ).toBeInTheDocument()
    await userEvent.clear(include)
    await userEvent.click(within(form).getByRole('button', { name: 'Save' }))
    await vi.waitFor(() => expect(calls.some((c) => c.init?.method === 'PATCH')).toBe(true))
    const sent = body(calls, 'PATCH', 'api/clients/ci')
    expect(sent.models).toEqual({ exclude: ['vllm/x'] })
    expect(sent.revision).toBe(3)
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
