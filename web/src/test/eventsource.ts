import { act } from '@testing-library/react'
import { vi } from 'vitest'

/** A stand-in for the browser's EventSource that a test drives: it records each stream opened, and emits events. */
export class FakeEventSource {
  static readonly CONNECTING = 0
  static readonly OPEN = 1
  static readonly CLOSED = 2
  static opened: FakeEventSource[] = []

  readyState = FakeEventSource.CONNECTING
  onerror: ((e: Event) => void) | null = null
  private listeners = new Map<string, ((e: MessageEvent<string>) => void)[]>()

  constructor(readonly url: string) {
    FakeEventSource.opened.push(this)
  }

  addEventListener(name: string, fn: (e: MessageEvent<string>) => void) {
    this.listeners.set(name, [...(this.listeners.get(name) ?? []), fn])
  }

  close() {
    this.readyState = FakeEventSource.CLOSED
  }

  /** Sends an event, as aigw's stream would. */
  emit(name: string, data: unknown) {
    this.readyState = FakeEventSource.OPEN
    act(() => {
      for (const fn of this.listeners.get(name) ?? []) fn(new MessageEvent(name, { data: JSON.stringify(data) }))
    })
  }

  /** Breaks the stream: closed for an HTTP error, which the browser doesn't retry, else a network error it does. */
  fail(closed: boolean) {
    this.readyState = closed ? FakeEventSource.CLOSED : FakeEventSource.CONNECTING
    act(() => this.onerror?.(new Event('error')))
  }

  /** The stream opened last. */
  static get last(): FakeEventSource {
    const es = FakeEventSource.opened[FakeEventSource.opened.length - 1]
    if (!es) throw new Error('no stream was opened')
    return es
  }
}

/** Puts the fake in the browser's place. */
export function installEventSource() {
  FakeEventSource.opened = []
  vi.stubGlobal('EventSource', FakeEventSource)
}
