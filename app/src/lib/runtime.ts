export interface RuntimeConfig {
  apiBase?: string
  wsBase?: string
}

declare global {
  interface Window {
    __NGINX_UI_CONFIG__?: RuntimeConfig
  }
}

function normalizeBase(value: string): string {
  return value.replace(/\/+$/, '')
}

export function getRuntimeConfig(): RuntimeConfig {
  return window.__NGINX_UI_CONFIG__ ?? {}
}

export function getAPIBase(): string {
  const configured = getRuntimeConfig().apiBase
  if (configured)
    return normalizeBase(configured)
  return normalizeBase(import.meta.env.VITE_API_ROOT || './api')
}

export function getWebSocketBase(protocol: string): string | undefined {
  const configured = getRuntimeConfig().wsBase
  if (configured) {
    const url = new URL(configured)
    url.protocol = protocol
    url.search = ''
    url.hash = ''
    return url.toString().replace(/\/?$/, '/')
  }
  const api = getRuntimeConfig().apiBase
  if (api && /^[a-z][a-z\d+\-.]*:\/\//i.test(api)) {
    const url = new URL(api)
    url.protocol = protocol
    url.pathname = '/'
    url.search = ''
    url.hash = ''
    return url.toString()
  }
  return undefined
}
