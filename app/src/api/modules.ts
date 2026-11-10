import { http } from '@uozi-admin/request'

export interface RuntimeModule {
  name: string
  version: string
  description: string
  enabled: boolean
  active: boolean
  installed_at?: string
  size: number
  kind?: string
  health?: string
  runtime?: string
  builtin?: boolean
  mandatory?: boolean
  routes?: Array<{ method: string, path: string }>
  menu?: Array<{ path: string, title: string, icon?: string }>
  permissions?: string[]
  dependencies?: string[]
  provides?: string[]
  capabilities?: string[]
  pages?: string[]
  features?: string[]
  legacy_routes?: Array<{ prefix: string }>
  settings?: ModuleSetting[]
  error?: string
}

export interface RegistryModule extends RuntimeModule {
  scope: 'local' | 'node'
  installed?: boolean
  available?: boolean
}

export interface ModuleRegistry {
  modules: RegistryModule[]
}

export interface StorageCollection {
  collection: string
  operations: string[]
}

export interface StorageGrant {
  module: string
  collections: string[]
  secrets: boolean
}

export interface StorageSnapshot {
  collections: StorageCollection[]
  grants: StorageGrant[]
  missing_grants?: string[]
  publisher: boolean
}

export interface StorageChangeEvent {
  schema: string
  collection: string
  id: string
  operation: string
  version: number
}

export interface AuditEventFilter {
  method?: string
  user_id?: string
  path?: string
  since?: string
}

export interface AuditEvent {
  time: string
  request_id?: string
  user_id?: string
  ip?: string
  method: string
  path: string
  status?: string
  latency?: string
}

export interface CapabilityProvider {
  module: string
  scope: 'local' | 'node'
  health?: string
}

export interface CapabilityState {
  available: boolean
  providers: CapabilityProvider[]
}

export interface CapabilityList {
  capabilities: Record<string, CapabilityState>
}

export interface ModuleSetting {
  key: string
  title: string
  description?: string
  type: string
  default?: string
  options?: string[]
}

export interface ModuleSettings {
  settings: ModuleSetting[]
  values: Record<string, string>
}

export interface ModuleArtifactInstallRequest {
  manifest: Record<string, unknown>
  artifact: string
  signature?: string
}

export interface ModuleConfig {
  signature_required: boolean
}

export interface NavigationMenu {
  module: string
  path: string
  title: string
  icon?: string
}

export interface NavigationPage {
  path: string
  module: string
  enabled: boolean
  missing_capabilities?: string[]
}

export interface Navigation {
  node_kind: 'full' | 'runtime'
  features: Record<string, boolean>
  menus: NavigationMenu[]
  pages: NavigationPage[]
  unsupported_pages: string[]
}

export interface RuntimeModuleList {
  modules: RuntimeModule[]
}

function localConfig(local = false) {
  return local
    ? { skipNodeProxy: true }
    : undefined
}

function auditQuery(limit: number, filter: AuditEventFilter): string {
  const params = new URLSearchParams()
  if (limit > 0)
    params.set('limit', String(limit))
  for (const [key, value] of Object.entries(filter)) {
    if (value)
      params.set(key, value)
  }
  return params.toString()
}

const modulesApi = {
  audits(limit = 100, local = true): Promise<{ audits: Array<{ time: string, module: string, action: string }> }> {
    return http.get(`/audit/module-actions?limit=${limit}`, localConfig(local)) as Promise<{ audits: Array<{ time: string, module: string, action: string }> }>
  },
  auditEvents(limit = 100, filter: AuditEventFilter = {}, local = true): Promise<{ events: AuditEvent[] }> {
    return http.get(`/audit/events?${auditQuery(limit, filter)}`, localConfig(local)) as Promise<{ events: AuditEvent[] }>
  },
  exportAuditEvents(filter: AuditEventFilter = {}, format: 'jsonl' | 'csv' = 'jsonl', local = true): Promise<Blob> {
    return http.get(`/audit/events/export?${auditQuery(0, filter)}&format=${format}`, {
      ...localConfig(local),
      responseType: 'blob',
    }) as Promise<Blob>
  },
  capabilities(local = false): Promise<CapabilityList> {
    return http.get('/modules/capabilities', localConfig(local)) as Promise<CapabilityList>
  },
  storage(local = true): Promise<{ storage: StorageSnapshot }> {
    return http.get('/modules/storage', localConfig(local)) as Promise<{ storage: StorageSnapshot }>
  },
  registry(): Promise<ModuleRegistry> {
    return http.get('/modules/registry') as Promise<ModuleRegistry>
  },
  config(local = true): Promise<ModuleConfig> {
    return http.get('/modules/config', localConfig(local)) as Promise<ModuleConfig>
  },
  install(payload: ModuleArtifactInstallRequest): Promise<RuntimeModule> {
    return http.post('/modules/install', payload, localConfig(true)) as Promise<RuntimeModule>
  },
  settings(name: string, local = false): Promise<ModuleSettings> {
    return http.get(`/modules/${encodeURIComponent(name)}/settings`, localConfig(local)) as Promise<ModuleSettings>
  },
  saveSettings(name: string, values: Record<string, string>, local = false): Promise<ModuleSettings> {
    return http.put(`/modules/${encodeURIComponent(name)}/settings`, { values }, localConfig(local)) as Promise<ModuleSettings>
  },
  navigation(): Promise<Navigation> {
    return http.get('/modules/navigation') as Promise<Navigation>
  },
  features(): Promise<{ features: Record<string, boolean> }> {
    return http.get('/modules/features') as Promise<{ features: Record<string, boolean> }>
  },
  list(): Promise<RuntimeModuleList> {
    return http.get('/modules') as Promise<RuntimeModuleList>
  },
  enable(name: string, local = false): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/enable`, undefined, localConfig(local)) as Promise<RuntimeModule>
  },
  rollback(name: string, local = false): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/rollback`, undefined, localConfig(local)) as Promise<RuntimeModule>
  },
  restartWorker(name: string, local = false): Promise<void> {
    return http.post(`/modules/${encodeURIComponent(name)}/restart`, undefined, localConfig(local)) as Promise<void>
  },
  disable(name: string, local = false): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/disable`, undefined, localConfig(local)) as Promise<RuntimeModule>
  },
  uninstall(name: string, cascade = false, purge = false, local = false): Promise<{ removed: string[], purged?: boolean }> {
    return http.delete(`/modules/${encodeURIComponent(name)}`, {
      ...localConfig(local),
      params: {
        cascade: cascade || undefined,
        purge: purge || undefined,
      },
    }) as Promise<{ removed: string[], purged?: boolean }>
  },
}

export default modulesApi
