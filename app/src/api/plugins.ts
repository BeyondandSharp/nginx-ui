import { http } from '@uozi-admin/request'

export interface PluginManifest {
  name: string
  version: string
  kind?: string
  runtime?: string
  builtin?: boolean
  mandatory?: boolean
  permissions?: string[]
  provides?: string[]
  capabilities?: string[]
  dependencies?: string[]
  routes?: Array<{ method: string, path: string }>
  menu?: Array<{ path: string, title: string, icon?: string }>
}

export interface Plugin {
  manifest: PluginManifest
  enabled: boolean
}

export interface PluginList {
  plugins: Plugin[]
}

const pluginsApi = {
  list(): Promise<PluginList> {
    return http.get('/plugins') as Promise<PluginList>
  },
  config(): Promise<{ signature_required: boolean }> {
    return http.get('/plugins/config') as Promise<{ signature_required: boolean }>
  },
  install(payload: { manifest: Record<string, unknown>, artifact: string, signature?: string }): Promise<Plugin> {
    return http.post('/plugins/install', payload) as Promise<Plugin>
  },
  enable(name: string): Promise<void> {
    return http.post(`/plugins/${encodeURIComponent(name)}/enable`) as Promise<void>
  },
  disable(name: string): Promise<void> {
    return http.post(`/plugins/${encodeURIComponent(name)}/disable`) as Promise<void>
  },
  rollback(name: string): Promise<void> {
    return http.post(`/plugins/${encodeURIComponent(name)}/rollback`) as Promise<void>
  },
  restartWorker(name: string): Promise<void> {
    return http.post(`/plugins/${encodeURIComponent(name)}/restart`) as Promise<void>
  },
  remove(name: string, cascade = false, purge = false): Promise<{ removed: string[] }> {
    return http.delete(`/plugins/${encodeURIComponent(name)}`, {
      params: { cascade: cascade || undefined, purge: purge || undefined },
    }) as Promise<{ removed: string[] }>
  },
  get(name: string): Promise<Plugin> {
    return http.get(`/plugins/${encodeURIComponent(name)}`) as Promise<Plugin>
  },
}

export default pluginsApi
