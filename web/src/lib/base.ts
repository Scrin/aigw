/** The path the UI is served at, such as /ui or /aigw/ui, from the <base href> aigw writes into the page. In
 * development there's no <base>, and the UI is at the root. */
export function basePath(): string {
  const href = document.querySelector('base')?.getAttribute('href')
  if (!href) return ''
  return new URL(href, document.location.href).pathname.replace(/\/$/, '')
}
