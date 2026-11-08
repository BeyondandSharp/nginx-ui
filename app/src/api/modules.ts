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
  audits(limit = 100): Promise<{ audits: Array<{ time: string, module: string, action: string }> }> {
    return http.get(`/audit/module-actions?limit=${limit}`) as Promise<{ audits: Array<{ time: string, module: string, action: string }> }>
  },
  auditEvents(limit = 100, filter: AuditEventFilter = {}): Promise<{ events: AuditEvent[] }> {
    return http.get(`/audit/events?${auditQuery(limit, filter)}`) as Promise<{ events: AuditEvent[] }>
  },
  exportAuditEvents(filter: AuditEventFilter = {}, format: 'jsonl' | 'csv' = 'jsonl'): Promise<Blob> {
    return http.get(`/audit/events/export?${auditQuery(0, filter)}&format=${format}`, { responseType: 'blob' }) as Promise<Blob>
  },
  capabilities(): Promise<CapabilityList> {
    return http.get('/modules/capabilities') as Promise<CapabilityList>
  },
  storage(): Promise<{ storage: StorageSnapshot }> {
    return http.get('/modules/storage') as Promise<{ storage: StorageSnapshot }>
  },
  registry(): Promise<ModuleRegistry> {
    return http.get('/modules/registry') as Promise<ModuleRegistry>
  },
  config(): Promise<ModuleConfig> {
    return http.get('/modules/config') as Promise<ModuleConfig>
  },
  install(payload: ModuleArtifactInstallRequest): Promise<RuntimeModule> {
    return http.post('/modules/install', payload) as Promise<RuntimeModule>
  },
  settings(name: string): Promise<ModuleSettings> {
    return http.get(`/modules/${encodeURIComponent(name)}/settings`) as Promise<ModuleSettings>
  },
  saveSettings(name: string, values: Record<string, string>): Promise<ModuleSettings> {
    return http.put(`/modules/${encodeURIComponent(name)}/settings`, { values }) as Promise<ModuleSettings>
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
  enable(name: string): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/enable`) as Promise<RuntimeModule>
  },
  rollback(name: string): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/rollback`) as Promise<RuntimeModule>
  },
  restartWorker(name: string): Promise<void> {
    return http.post(`/modules/${encodeURIComponent(name)}/restart`) as Promise<void>
  },
  disable(name: string): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/disable`) as Promise<RuntimeModule>
  },
  uninstall(name: string, cascade = false, purge = false): Promise<{ removed: string[], purged?: boolean }> {
    return http.delete(`/modules/${encodeURIComponent(name)}`, {
      params: {
        cascade: cascade || undefined,
        purge: purge || undefined,
      },
    }) as Promise<{ removed: string[], purged?: boolean }>
  },
}

export default modulesApi
