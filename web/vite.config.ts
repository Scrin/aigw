import { defineConfig } from 'vitest/config'
import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'

// The build goes straight into the Go package that embeds it (go build -tags embed). Its base is relative: aigw serves
// the UI under a path the config chooses, and writes a <base href> into index.html, so one build works under any.
// In development the page is at the root, and its API calls (api/…) go to a local `aigw serve` at AIGW_API, on port
// 8080 unless it says otherwise, under the UI's path, /ui unless AIGW_UI_PATH says otherwise.
const uiPath = process.env.AIGW_UI_PATH ?? '/ui'

export default defineConfig({
  base: './',
  plugins: [react(), tailwindcss()],
  build: { outDir: '../internal/webui/dist', emptyOutDir: true },
  server: {
    proxy: {
      '/api': {
        target: process.env.AIGW_API ?? 'http://127.0.0.1:8080',
        rewrite: (path) => uiPath + path,
      },
    },
  },
  test: {
    environment: 'jsdom',
    setupFiles: ['./src/test/setup.ts'],
  },
})
