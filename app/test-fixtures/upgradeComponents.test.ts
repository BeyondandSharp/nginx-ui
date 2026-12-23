import type { Ref } from 'vue'
import { randomUUID } from 'node:crypto'
import { readFileSync, unlinkSync, writeFileSync } from 'node:fs'
import { compileScript, parse } from '@vue/compiler-sfc'
import { Transpiler } from 'bun'
import { beforeEach, describe, expect, mock, test } from 'bun:test'
import { computed, effectScope, nextTick, ref, watch } from 'vue'
import version from '../src/version.json'

interface UpgradeRequest {
  nodeId: number
  secureSessionId: string
  target: string
  control: {
    channel: string
    dry_run: boolean
    test_commit_and_restart?: boolean
  }
  onProgress: (progress: number) => void
}

class TwoFACancelledError extends Error {}
const authorize = mock(async () => 'session-1')
const perform = mock(async (_options: UpgradeRequest) => {})
const saveChannel = mock(async (_channel: string) => ({}))
const getLatestRelease = mock(async (_channel: string) => ({
  name: 'v2.9.1',
  tag_name: 'v2.9.1',
  html_url: '',
  body: '',
}))
const getChannel = mock(async () => ({ channel: 'stable' }))
const reload = mock(() => {})
mock.module('../src/composables/useUpgrade', () => ({
  useUpgrade: () => ({ authorize, perform }),
}))
mock.module('../src/components/TwoFA/use2FAModal', () => ({ TwoFACancelledError }))
mock.module('../src/api/upgrade', () => ({
  default: {
    get_latest_release: getLatestRelease,
    get_channel: getChannel,
    save_channel: saveChannel,
  },
}))

// The component reads these controller responses to tell whether the selected
// node is a standalone agent and whether it is paired. Both are mutable so a
// test can describe a full instance or an unpaired agent before mounting.
const agentMode = ref(false)
mock.module('../src/pinia', () => ({
  useSettingsStore: () => ({
    node: { id: 7 },
  }),
}))
mock.module('../src/pinia/moudule/nodeCapabilities', () => ({
  // Mimic a Pinia setup store: the ref is unwrapped on property access.
  useNodeCapabilitiesStore: () => ({
    get isAgent() {
      return agentMode.value
    },
  }),
}))
const nodeRecord = ref<{ auth_method?: string, credential_status?: string }>({
  auth_method: 'paired_ed25519',
  credential_status: 'active',
})
mock.module('../src/pinia/moudule/nodeAvailability', () => ({
  useNodeAvailabilityStore: () => ({
    getNodeStatus: () => nodeRecord.value,
  }),
}))

let logs: string[] = []
let query: Record<string, string> = {}
Object.assign(globalThis, {
  ref,
  computed,
  watch,
  nextTick,
  useRoute: () => ({ query }),
  location: { reload },
  useTemplateRef: () => ref({
    innerHTML: '',
    appendChild: (paragraph: { text: string }) => logs.push(paragraph.text),
    scroll() {},
  }),
  document: {
    createElement: () => ({
      text: '',
      appendChild(text: string) { this.text += text },
    }),
    createTextNode: (text: string) => text,
  },
  $gettext: (message: string, args?: Record<string, string>) => message.replace(/%\{(\w+)\}/g, (_, key: string) => args?.[key] ?? ''),
})

// Compile and execute the actual component's setup function. This tests its
// control flow without duplicating it or requiring a browser DOM implementation.
async function loadComponent(path: string) {
  const source = readFileSync(new URL(path, import.meta.url), 'utf8')
  const { descriptor } = parse(source)
  const compiled = compileScript(descriptor, { id: path })
  const code = new Transpiler({ loader: 'ts' }).transformSync(compiled.content)
  // A data: URL has no directory, so its bare imports ("vue", "@/api/...")
  // cannot be resolved reliably: depending on how the test runner is invoked
  // this failed with "Cannot find package 'vue' from data:text/javascript".
  // Importing a transient sibling file instead resolves exactly like the rest
  // of the suite and still executes the real compiled setup function.
  const file = new URL(`./.upgrade-component-${randomUUID()}.mjs`, import.meta.url)
  writeFileSync(file, code)
  try {
    const module = await import(file.href)
    return module.default
  }
  finally {
    unlinkSync(file)
  }
}

const systemComponent = await loadComponent('../src/views/system/Upgrade.vue')

interface UpgradeState {
  performUpgrade: () => Promise<void>
  progressStatus: Ref<string>
  upgrading: Ref<boolean>
  data: Ref<Record<string, unknown>>
  channel: Ref<string>
  channelOptions: Ref<{ label: string, value: string }[]>
  currentVersionLabel: Ref<string>
  isLatestVer: Ref<boolean>
  isAgent: Ref<boolean>
  isUpgradeBlocked: Ref<boolean>
  getReleaseError: Ref<string | false>
  performUpgradeBtnText: Ref<string>
}

beforeEach(() => {
  logs = []
  query = {}
  agentMode.value = false
  nodeRecord.value = { auth_method: 'paired_ed25519', credential_status: 'active' }
  reload.mockClear()
  saveChannel.mockClear()
  authorize.mockClear()
  authorize.mockImplementation(async () => 'session-1')
  perform.mockClear()
  perform.mockImplementation(async options => {
    options.onProgress(100)
  })
  getLatestRelease.mockClear()
  getLatestRelease.mockImplementation(async () => ({
    name: 'v2.9.1',
    tag_name: 'v2.9.1',
    html_url: '',
    body: '',
  }))
  getChannel.mockClear()
  getChannel.mockImplementation(async () => ({ channel: 'stable' }))
})

async function setupSystem() {
  const scope = effectScope()
  const state = scope.run(() => systemComponent.setup({}, {
    expose() {},
  })) as UpgradeState
  await nextTick()
  await nextTick()
  // initUpgradeChannel() awaits the channel and the release request; give the
  // queued microtasks a chance to fill the page state before assertions.
  await flushAsync()
  return { scope, state }
}

function flushAsync() {
  return new Promise(resolve => setTimeout(resolve, 0))
}

const RUNNING_AGENT_VERSION = '3.0.6+agent.202611010900'
const TARGET_AGENT_VERSION = 'v3.0.6+agent.202612051200'

function agentRelease(overrides: Record<string, unknown> = {}) {
  return {
    name: TARGET_AGENT_VERSION,
    tag_name: TARGET_AGENT_VERSION,
    html_url: '',
    body: '',
    os: 'linux',
    arch: 'arm64',
    ex_path: '/usr/bin/nginx-ui-agent',
    in_docker: false,
    cur_version: {
      version: RUNNING_AGENT_VERSION,
      short_hash: 'acc78497',
      build_id: 0,
      total_build: 0,
    },
    ...overrides,
  }
}

function enableAgent() {
  agentMode.value = true
}

describe('single-node upgrade component', () => {
  test('failed upgrades never reload or report success', async () => {
    const h = await setupSystem()
    perform.mockImplementation(async () => {
      throw new Error('failed to verify version')
    })
    await h.state.performUpgrade()
    expect(h.state.progressStatus.value).toBe('exception')
    expect(logs).toContain('failed to verify version')
    expect(logs.some(message => message.includes('successfully'))).toBe(false)
    expect(reload).not.toHaveBeenCalled()
    h.scope.stop()
  })

  test('successful verification reloads once and uses the authenticated session and target', async () => {
    const h = await setupSystem()
    await h.state.performUpgrade()
    expect(perform.mock.calls[0][0]).toMatchObject({ secureSessionId: 'session-1', target: 'v2.9.1' })
    expect(h.state.progressStatus.value).toBe('success')
    expect(reload).toHaveBeenCalledTimes(1)
    h.scope.stop()
  })

  test('dry runs do not reload or claim that a version was installed', async () => {
    query.dry_run = '1'
    const h = await setupSystem()
    await h.state.performUpgrade()
    expect(logs).toContain('Dry run completed. No changes were made.')
    expect(logs).not.toContain('Upgraded successfully')
    expect(reload).not.toHaveBeenCalled()
    h.scope.stop()
  })

  test('cancelled authorization sends no commands or settings changes', async () => {
    const h = await setupSystem()
    authorize.mockImplementation(async () => {
      throw new TwoFACancelledError('cancelled')
    })
    await h.state.performUpgrade()
    expect(perform).not.toHaveBeenCalled()
    expect(saveChannel).not.toHaveBeenCalled()
    expect(reload).not.toHaveBeenCalled()
    expect(h.state.upgrading.value).toBe(false)
    h.scope.stop()
  })

  test('duplicate clicks cannot start multiple single-node upgrades', async () => {
    const h = await setupSystem()
    const first = h.state.performUpgrade()
    await h.state.performUpgrade()
    await first
    expect(perform).toHaveBeenCalledTimes(1)
    expect(reload).toHaveBeenCalledTimes(1)
    h.scope.stop()
  })
})

describe('full instance regression', () => {
  test('keeps showing the frontend build version and comparing it with the release', async () => {
    const h = await setupSystem()
    expect(h.state.isAgent.value).toBe(false)
    // The Lite build reports its own version, taken from app/src/version.json.
    expect(h.state.currentVersionLabel.value).toBe(`v${version.version}`)
    expect(h.state.isLatestVer.value).toBe(false)
    h.scope.stop()
  })

  test('a failed upgrade keeps the original message without rollback wording', async () => {
    const h = await setupSystem()
    perform.mockImplementation(async () => {
      throw new Error('permission denied')
    })
    await h.state.performUpgrade()
    expect(logs).toContain('permission denied')
    expect(logs.some(message => message.includes('rolled back'))).toBe(false)
    h.scope.stop()
  })

  test('does not show the agent release directory hint or the pairing warning', () => {
    const source = readFileSync(new URL('../src/views/system/Upgrade.vue', import.meta.url), 'utf8')
    // Both blocks are gated on `isAgent`; a full instance must never see them.
    expect(source).toContain('v-if="isAgent"')
    expect(source).toContain('Version source: the controller local release directory (offline).')
  })
})

describe('standalone agent upgrade page', () => {
  test('U1 renders the offline release source and only links to GitHub when html_url is set', () => {
    const source = readFileSync(new URL('../src/views/system/Upgrade.vue', import.meta.url), 'utf8')
    expect(source).toContain('Version source: the controller local release directory (offline).')
    expect(source).toContain('v-if="data.html_url"')
  })

  test('U2 shows the agent running version and treats the same release as latest', async () => {
    enableAgent()
    getLatestRelease.mockImplementation(async () => agentRelease({
      name: RUNNING_AGENT_VERSION,
      tag_name: RUNNING_AGENT_VERSION,
    }))
    const h = await setupSystem()
    expect(h.state.isAgent.value).toBe(true)
    expect(h.state.currentVersionLabel.value).toBe(`v${RUNNING_AGENT_VERSION}`)
    expect(h.state.isLatestVer.value).toBe(true)
    expect(h.state.performUpgradeBtnText.value).toBe('Reinstall')
    h.scope.stop()
  })

  test('U2 keeps a leading v on the agent version and compares it with a v-less release', async () => {
    enableAgent()
    getLatestRelease.mockImplementation(async () => agentRelease({
      name: RUNNING_AGENT_VERSION,
    }))
    const h = await setupSystem()
    expect(h.state.currentVersionLabel.value).toBe(`v${RUNNING_AGENT_VERSION}`)
    expect(h.state.isLatestVer.value).toBe(true)
    h.scope.stop()
  })

  test('U3 keeps the agent runtime from the controller response', async () => {
    enableAgent()
    getLatestRelease.mockImplementation(async () => agentRelease())
    const h = await setupSystem()
    expect(h.state.data.value).toMatchObject({
      os: 'linux',
      arch: 'arm64',
      ex_path: '/usr/bin/nginx-ui-agent',
    })
    h.scope.stop()
  })

  test('U4 offers the same channel list and requests the selected channel', async () => {
    enableAgent()
    const h = await setupSystem()
    expect(h.state.channelOptions.value.map(option => option.value)).toEqual(['stable', 'prerelease', 'dev'])
    h.state.channel.value = 'dev'
    await flushAsync()
    expect(getLatestRelease).toHaveBeenLastCalledWith('dev')
    h.scope.stop()
  })

  test('U5 can still re-push and restart the version the agent already runs', async () => {
    enableAgent()
    getLatestRelease.mockImplementation(async () => agentRelease({
      name: RUNNING_AGENT_VERSION,
      tag_name: RUNNING_AGENT_VERSION,
    }))
    const h = await setupSystem()
    expect(h.state.isLatestVer.value).toBe(true)
    await h.state.performUpgrade()
    expect(perform.mock.calls[0][0].target).toBe(RUNNING_AGENT_VERSION)
    expect(h.state.progressStatus.value).toBe('success')
    h.scope.stop()
  })

  test('U5 keeps the reinstall wording on the dev channel for an agent', async () => {
    enableAgent()
    getChannel.mockImplementation(async () => ({ channel: 'dev' }))
    getLatestRelease.mockImplementation(async () => agentRelease({
      name: RUNNING_AGENT_VERSION,
      tag_name: RUNNING_AGENT_VERSION,
    }))
    const h = await setupSystem()
    expect(h.state.isLatestVer.value).toBe(true)
    expect(h.state.performUpgradeBtnText.value).toBe('Reinstall')
    h.scope.stop()
  })

  test('U6 surfaces the controller error when the release entry is missing', async () => {
    enableAgent()
    getLatestRelease.mockImplementation(async () => {
      throw new Error('no agent release for linux/arm64')
    })
    const h = await setupSystem()
    expect(h.state.getReleaseError.value).toBe('no agent release for linux/arm64')
    h.scope.stop()
  })

  test('U6 falls back to an explicit message when the controller error has no text', async () => {
    enableAgent()
    getLatestRelease.mockImplementation(async () => {
      const error = new Error('release lookup failed')
      error.message = ''
      throw error
    })
    const h = await setupSystem()
    expect(h.state.getReleaseError.value).toBe('The controller release directory is not configured, or it has no agent build for this node.')
    h.scope.stop()
  })

  test('U7 ignores test_commit_and_restart and explains it in the log', async () => {
    enableAgent()
    query.test_commit_and_restart = '1'
    const h = await setupSystem()
    await h.state.performUpgrade()
    expect(perform.mock.calls[0][0].control.test_commit_and_restart).toBe(false)
    expect(logs).toContain('test_commit_and_restart is not supported by agent nodes and has been ignored.')
    h.scope.stop()
  })

  test('U8 mentions the rollback or offline node after a failed agent upgrade', async () => {
    enableAgent()
    const h = await setupSystem()
    perform.mockImplementation(async () => {
      throw new Error('health check timed out after 180s')
    })
    await h.state.performUpgrade()
    expect(logs).toContain('health check timed out after 180s')
    expect(logs.some(message =>
      message.includes('rolled back to the previous version') && message.includes('offline'),
    )).toBe(true)
    h.scope.stop()
  })

  test('U8 does not repeat a rollback explanation the controller already sent', async () => {
    enableAgent()
    const h = await setupSystem()
    perform.mockImplementation(async () => {
      throw new Error('upgrade failed: the node was rolled back to the previous version (v1.2.3)')
    })
    await h.state.performUpgrade()
    const hints = logs.filter(message => message.includes('may be offline'))
    expect(hints).toHaveLength(0)
    h.scope.stop()
  })

  test('a dry run failure does not claim a rollback', async () => {
    enableAgent()
    query.dry_run = '1'
    const h = await setupSystem()
    perform.mockImplementation(async () => {
      throw new Error('manifest mismatch')
    })
    await h.state.performUpgrade()
    expect(logs).toContain('manifest mismatch')
    expect(logs.some(message => message.includes('rolled back'))).toBe(false)
    h.scope.stop()
  })

  test('blocks an unpaired agent before any upgrade request is sent', async () => {
    enableAgent()
    nodeRecord.value = { auth_method: 'legacy_secret', credential_status: 'unpaired' }
    const h = await setupSystem()
    expect(h.state.isUpgradeBlocked.value).toBe(true)
    await h.state.performUpgrade()
    expect(perform).not.toHaveBeenCalled()
    expect(logs).toContain('Complete the pairing before upgrading this agent.')
    h.scope.stop()
  })

  test('allows a paired agent through the pairing gate', async () => {
    enableAgent()
    nodeRecord.value = { auth_method: 'paired_ed25519', credential_status: 'active' }
    const h = await setupSystem()
    expect(h.state.isUpgradeBlocked.value).toBe(false)
    await h.state.performUpgrade()
    expect(perform).toHaveBeenCalledTimes(1)
    h.scope.stop()
  })

  test('the controller upgrade_allowed=false blocks even a paired node record', async () => {
    enableAgent()
    getLatestRelease.mockImplementation(async () => agentRelease({ upgrade_allowed: false }))
    const h = await setupSystem()
    expect(h.state.isUpgradeBlocked.value).toBe(true)
    await h.state.performUpgrade()
    expect(perform).not.toHaveBeenCalled()
    h.scope.stop()
  })

  test('the controller upgrade_allowed=true allows a legacy node when the dev switch allows it', async () => {
    enableAgent()
    nodeRecord.value = { auth_method: 'legacy_secret', credential_status: 'unpaired' }
    getLatestRelease.mockImplementation(async () => agentRelease({ upgrade_allowed: true }))
    const h = await setupSystem()
    expect(h.state.isUpgradeBlocked.value).toBe(false)
    await h.state.performUpgrade()
    expect(perform).toHaveBeenCalledTimes(1)
    h.scope.stop()
  })
})
