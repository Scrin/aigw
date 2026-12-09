import { afterEach, describe, expect, it } from 'vitest'
import { basePath } from './base'

describe('basePath', () => {
  afterEach(() => document.querySelector('base')?.remove())

  it('is the root without a <base>', () => {
    expect(basePath()).toBe('')
  })

  it("is the <base href>'s path without its slash", () => {
    const b = document.createElement('base')
    b.setAttribute('href', '/aigw/ui/')
    document.head.append(b)
    expect(basePath()).toBe('/aigw/ui')
  })
})
