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
  runtime?: string
  routes?: Array<{ method: string, path: string }>
  menu?: Array<{ path: string, title: string, icon?: string }>
  permissions?: string[]
  error?: string
}

export interface RuntimeModuleList {
  modules: RuntimeModule[]
}

const modulesApi = {
  list(): Promise<RuntimeModuleList> {
    return http.get('/modules') as Promise<RuntimeModuleList>
  },
  enable(name: string): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/enable`) as Promise<RuntimeModule>
  },
  disable(name: string): Promise<RuntimeModule> {
    return http.post(`/modules/${encodeURIComponent(name)}/disable`) as Promise<RuntimeModule>
  },
}

export default modulesApi
