import { http } from '@uozi-admin/request'

export interface RuntimeInfo {
  name: string
  os: string
  arch: string
  ex_path: string
  cur_version: Info
  in_docker: boolean
}

export interface Info {
  version: string
  build_id: number
  total_build: number
  short_hash: string
  instance_id?: string
}

export interface ReleaseInfo extends RuntimeInfo {
  tag_name?: string
  html_url: string
  published_at: string
  body: string
  /**
   * Whether the controller will accept an upgrade of the selected agent node.
   * Only the controller-local release answer for a standalone agent sets it:
   * false covers an unpaired/revoked node, or a legacy node while the
   * controller does not allow legacy upgrades. Absent on the public release
   * endpoint and on older controllers, where the page falls back to the node's
   * pairing fields.
   */
  upgrade_allowed?: boolean
}

const upgrade = {
  get_latest_release(channel: string) {
    return http.get('/upgrade/release', {
      params: {
        channel,
      },
    })
  },
  get_channel() {
    return http.get('/upgrade/channel')
  },
  save_channel(channel: string) {
    return http.post('/upgrade/channel', { channel })
  },
  current_version(nodeId?: number, signal?: AbortSignal) {
    return http.get<Info>('/upgrade/current', {
      skipNodeProxy: nodeId !== undefined,
      headers: nodeId
        ? { 'X-Node-ID': nodeId }
        : undefined,
      timeout: 5000,
      signal,
      skipErrHandling: true,
    })
  },
}

export default upgrade
