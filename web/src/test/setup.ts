import '@testing-library/jest-dom/vitest'
import { cleanup } from '@testing-library/react'
import { afterEach, vi } from 'vitest'

// Without Vitest's globals, Testing Library can't register its own cleanup: each test gets a fresh document.
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
