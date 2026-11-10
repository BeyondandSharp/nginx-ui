<script setup lang="ts">
import type { Dayjs } from 'dayjs'
import type { AuditEvent, AuditEventFilter, CapabilityState, ModuleSetting, RegistryModule, StorageSnapshot } from '@/api/modules'
import { message } from 'antdv-next'
import modulesApi from '@/api/modules'
import { useStorageEvents } from '@/composables/useStorageEvents'
import { bytesToSize } from '@/lib/helper'
import { refreshNavigation } from '@/lib/node/navigation'
import { useSettingsStore } from '@/pinia'

const modules = ref<RegistryModule[]>([])
const route = useRoute()
const settingsStore = useSettingsStore()

// The controller list and the selected node's list are separate menus. Both
// render this page; the route decides which half of the registry is shown and
// keeps the controller-only panels out of the node page.
const scope = computed<'local' | 'node'>(() => route.meta.moduleScope === 'node'
  ? 'node'
  : 'local')
const isLocalScope = computed(() => scope.value === 'local')
const pageTitle = computed(() => isLocalScope.value
  ? $gettext('Module Management')
  : $gettext('Node Modules'))
const emptyDescription = computed(() => {
  if (isLocalScope.value)
    return $gettext('No modules installed')
  return settingsStore.node.id
    ? $gettext('No modules installed on this node')
    : $gettext('Select a node to manage its modules')
})
const displayModules = computed(() => modules.value.filter(module => module.scope === scope.value))

const capabilities = ref<Record<string, CapabilityState>>({})
const storageSnapshot = ref<StorageSnapshot | null>(null)
const auditEvents = ref<AuditEvent[]>([])
const auditMethod = ref('')
const auditPath = ref('')
const auditSince = ref<Dayjs | null>(null)
const auditFormat = ref<'jsonl' | 'csv'>('jsonl')
const auditLoading = ref(false)
const auditMethodOptions = ['POST', 'PUT', 'PATCH', 'DELETE'].map(method => ({ label: method, value: method }))
const auditFormatOptions: Array<{ label: string, value: 'jsonl' | 'csv' }> = [
  { label: 'JSONL', value: 'jsonl' },
  { label: 'CSV', value: 'csv' },
]
const audits = ref<Array<{ time: string, module: string, action: string }>>([])
const loading = ref(true)
const toggling = ref<Record<string, boolean>>({})
const installing = ref<Record<string, boolean>>({})
const settingsOpen = ref(false)
const settingsModule = ref<RegistryModule | null>(null)
const settingsSchema = ref<ModuleSetting[]>([])
const settingsValues = ref<Record<string, string>>({})
const settingsSaving = ref(false)
const signatureRequired = ref(false)
const installOpen = ref(false)
const installManifest = ref('')
const installArtifact = ref('')
const installSignature = ref('')
const installingArtifact = ref(false)
const purgeData = ref(false)

function moduleKey(module: RegistryModule): string {
  return `${module.scope}:${module.name}`
}

interface ModuleTreeNode {
  key: string
  module: RegistryModule
  children: ModuleTreeNode[]
}

interface ModuleRow {
  key: string
  module: RegistryModule
  depth: number
}

// providerFor resolves the parent of a module in the dependency tree. Hard
// dependencies win over capability requirements; a capability already served by
// the core storage host (store:...) does not create an edge.
function providerFor(module: RegistryModule, nodes: ModuleTreeNode[]): ModuleTreeNode | undefined {
  const candidates = nodes.filter(node => node.module.name !== module.name || node.module.scope !== module.scope)
  for (const dependency of module.dependencies ?? []) {
    const sameScope = candidates.find(node => node.module.name === dependency && node.module.scope === module.scope)
    if (sameScope)
      return sameScope
    const anyScope = candidates.find(node => node.module.name === dependency)
    if (anyScope)
      return anyScope
  }
  for (const capability of module.capabilities ?? []) {
    if (capability.startsWith('store:'))
      continue
    const sameScope = candidates.find(node =>
      node.module.scope === module.scope && (node.module.provides ?? []).includes(capability),
    )
    if (sameScope)
      return sameScope
    const anyScope = candidates.find(node => (node.module.provides ?? []).includes(capability))
    if (anyScope)
      return anyScope
  }
  return undefined
}

function wouldCreateCycle(key: string, parentKey: string, parentOf: Map<string, string>): boolean {
  const seen = new Set<string>()
  let current: string | undefined = parentKey
  while (current && !seen.has(current)) {
    if (current === key)
      return true
    seen.add(current)
    current = parentOf.get(current)
  }
  return false
}

const moduleTree = computed<ModuleTreeNode[]>(() => {
  const nodes = displayModules.value.map(module => ({
    key: moduleKey(module),
    module,
    children: [] as ModuleTreeNode[],
  }))
  const parentOf = new Map<string, string>()
  const roots: ModuleTreeNode[] = []
  const ordered = [...nodes].sort((left, right) => left.module.name.localeCompare(right.module.name))
  for (const node of ordered) {
    const parent = providerFor(node.module, nodes)
    if (parent && parent.key !== node.key && !wouldCreateCycle(node.key, parent.key, parentOf)) {
      parent.children.push(node)
      parentOf.set(node.key, parent.key)
    }
    else {
      roots.push(node)
    }
  }
  const sortNodes = (items: ModuleTreeNode[]) => {
    // Keep the controller tree first, then the selected node's modules; each
    // level stays alphabetical so the same module name is easy to find.
    items.sort((left, right) => {
      if (left.module.scope !== right.module.scope)
        return left.module.scope.localeCompare(right.module.scope)
      return left.module.name.localeCompare(right.module.name)
    })
    items.forEach(item => sortNodes(item.children))
  }
  sortNodes(roots)
  return roots
})

// moduleRows flattens the tree for rendering with a depth-based indent and a
// vertical dependency guide.
const moduleRows = computed<ModuleRow[]>(() => {
  const rows: ModuleRow[] = []
  const walk = (nodes: ModuleTreeNode[], depth: number) => {
    for (const node of nodes) {
      rows.push({ key: node.key, module: node.module, depth })
      walk(node.children, depth + 1)
    }
  }
  walk(moduleTree.value, 0)
  return rows
})

async function refreshStorage() {
  const response = await modulesApi.storage().catch(() => null)
  if (response)
    storageSnapshot.value = response.storage ?? null
}

useStorageEvents(event => {
  // The storage card only reflects committed writes; ignore other schemas.
  if (event.schema === 'store.v1')
    void refreshStorage()
})

async function load() {
  loading.value = true
  try {
    const response = await modulesApi.registry()
    modules.value = response.modules ?? []
    if (!isLocalScope.value) {
      // Capabilities, storage, audit and signed-install state belong to the
      // controller, not to the selected node.
      audits.value = []
      auditEvents.value = []
      capabilities.value = {}
      storageSnapshot.value = null
      signatureRequired.value = false
      return
    }
    const [auditResponse, eventResponse, capabilityResponse, storageResponse, configResponse] = await Promise.all([
      // The audit and capability endpoints belong to optional modules; a
      // disabled module must not break the module manager itself.
      modulesApi.audits(20).catch(() => ({ audits: [] })),
      modulesApi.auditEvents(20).catch(() => ({ events: [] })),
      modulesApi.capabilities(true).catch(() => ({ capabilities: {} })),
      modulesApi.storage().catch(() => ({ storage: null })),
      modulesApi.config().catch(() => ({ signature_required: false })),
    ])
    audits.value = auditResponse.audits ?? []
    auditEvents.value = eventResponse.events ?? []
    capabilities.value = capabilityResponse.capabilities ?? {}
    storageSnapshot.value = storageResponse.storage ?? null
    signatureRequired.value = configResponse.signature_required
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
  finally {
    loading.value = false
  }
}

async function toggle(module: RegistryModule, enabled: boolean) {
  const key = moduleKey(module)
  toggling.value[key] = true
  try {
    if (enabled)
      await modulesApi.enable(module.name, module.scope === 'local')
    else
      await modulesApi.disable(module.name, module.scope === 'local')
    await Promise.all([
      load(),
      refreshNavigation(),
    ])
    message.success(enabled
      ? $gettext('Module enabled')
      : $gettext('Module disabled'))
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
  finally {
    toggling.value[key] = false
  }
}

async function rollback(module: RegistryModule) {
  try {
    await modulesApi.rollback(module.name, module.scope === 'local')
    await load()
    message.success($gettext('Module rolled back'))
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
}

async function install(module: RegistryModule) {
  const key = moduleKey(module)
  installing.value[key] = true
  try {
    // Enabling installs a bundled module on either node: the local runner
    // installs from the distribution, the node API does the same on demand.
    await modulesApi.enable(module.name, module.scope === 'local')
    await load()
    refreshNavigation()
    message.success($gettext('Module installed'))
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
  finally {
    installing.value[key] = false
  }
}

async function installModuleArtifact() {
  installingArtifact.value = true
  try {
    const manifest = JSON.parse(installManifest.value)
    await modulesApi.install({
      manifest,
      artifact: installArtifact.value.trim(),
      signature: installSignature.value.trim() || undefined,
    })
    installOpen.value = false
    installManifest.value = ''
    installArtifact.value = ''
    installSignature.value = ''
    await load()
    refreshNavigation()
    message.success($gettext('Module installed'))
  }
  catch (error) {
    if (error instanceof SyntaxError)
      message.error($gettext('Manifest must be valid JSON'))
    // Other failures are reported by the HTTP interceptor.
  }
  finally {
    installingArtifact.value = false
  }
}

async function openSettings(module: RegistryModule) {
  try {
    const response = await modulesApi.settings(module.name, module.scope === 'local')
    settingsSchema.value = response.settings ?? []
    settingsValues.value = { ...response.values }
    settingsModule.value = module
    settingsOpen.value = true
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
}

function settingValue(key: string): string {
  return settingsValues.value[key] ?? ''
}

function setSetting(key: string, value: string) {
  settingsValues.value = { ...settingsValues.value, [key]: value }
}

async function saveSettings() {
  if (!settingsModule.value)
    return
  settingsSaving.value = true
  try {
    await modulesApi.saveSettings(settingsModule.value.name, settingsValues.value, settingsModule.value.scope === 'local')
    settingsOpen.value = false
    await load()
    message.success($gettext('Module settings saved'))
  }
  finally {
    settingsSaving.value = false
  }
}

function dependentsOf(module: RegistryModule): RegistryModule[] {
  return displayModules.value.filter(candidate =>
    candidate.name !== module.name
    && candidate.installed !== false
    && (candidate.dependencies ?? []).includes(module.name),
  )
}

function uninstallTitle(module: RegistryModule): string {
  const dependents = dependentsOf(module).map(candidate => candidate.name)
  if (dependents.length > 0) {
    return $gettext('Uninstall this module and its dependents: %{modules}?', {
      modules: dependents.join(', '),
    })
  }
  if (module.builtin)
    return $gettext('Uninstall this module? It stays compiled into the core and can be installed again.')
  if (purgeData.value && module.scope === 'local')
    return $gettext('Uninstall this module and delete its private data?')
  return $gettext('Uninstall this module? Its files are removed and its data directory is kept.')
}

async function uninstall(module: RegistryModule) {
  try {
    const response = await modulesApi.uninstall(
      module.name,
      dependentsOf(module).length > 0,
      purgeData.value && module.scope === 'local',
      module.scope === 'local',
    )
    await load()
    refreshNavigation()
    const removed = response?.removed ?? []
    message.success(removed.length > 1
      ? $gettext('Modules uninstalled: %{modules}', {
          modules: removed.join(', '),
        })
      : $gettext('Module uninstalled'))
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
}

function auditFilter(): AuditEventFilter {
  const filter: AuditEventFilter = {}
  if (auditMethod.value)
    filter.method = auditMethod.value
  if (auditPath.value)
    filter.path = auditPath.value
  if (auditSince.value) {
    // The backend parses `since` as RFC 3339; send the start of the selected
    // local day with its UTC offset.
    filter.since = auditSince.value.startOf('day').format('YYYY-MM-DDTHH:mm:ssZ')
  }
  return filter
}

async function refreshAuditEvents() {
  auditLoading.value = true
  try {
    const response = await modulesApi.auditEvents(50, auditFilter())
    auditEvents.value = response.events ?? []
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
  finally {
    auditLoading.value = false
  }
}

async function exportAuditEvents() {
  try {
    const format = auditFormat.value
    const blob = await modulesApi.exportAuditEvents(auditFilter(), format)
    const url = window.URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = `audit-${new Date().toISOString().slice(0, 10)}.${format}`
    document.body.appendChild(link)
    link.click()
    document.body.removeChild(link)
    window.URL.revokeObjectURL(url)
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
}

function auditStatusColor(status: string): string {
  if (status.startsWith('2'))
    return 'green'
  if (status.startsWith('4'))
    return 'orange'
  return 'red'
}

async function restart(module: RegistryModule) {
  try {
    await modulesApi.restartWorker(module.name, module.scope === 'local')
    message.success($gettext('Worker restarted'))
  }
  catch {
    // The HTTP interceptor already reported the failure.
  }
}

watch(scope, () => {
  void load()
})
watch(() => settingsStore.node.id, () => {
  if (!isLocalScope.value)
    void load()
})

onMounted(load)
</script>

<template>
  <div class="p-6">
    <ACard :title="pageTitle" variant="borderless">
      <div v-if="isLocalScope" class="mb-4 flex flex-wrap items-center gap-3">
        <ATag :color="signatureRequired ? 'green' : 'orange'">
          {{ signatureRequired ? $gettext('Signed modules required') : $gettext('Local trusted mode') }}
        </ATag>
        <AButton type="primary" @click="installOpen = true">
          {{ $gettext('Install from artifact') }}
        </AButton>
        <ACheckbox v-model:checked="purgeData">
          {{ $gettext('Also delete module data when uninstalling') }}
        </ACheckbox>
      </div>
      <ASpin :spinning="loading">
        <AEmpty v-if="!displayModules.length" :description="emptyDescription" />
        <div v-else class="module-tree">
          <div
            v-for="({ module, depth, key }) in moduleRows"
            :key="key"
            class="module-tree-row"
            :class="{ 'module-tree-child': depth > 0 }"
            :style="{ marginLeft: `${depth * 24}px` }"
          >
            <ACard size="small" variant="outlined">
              <div class="flex flex-wrap items-center justify-between gap-4">
                <div class="min-w-0">
                  <div class="flex flex-wrap items-center gap-2">
                    <span class="text-base font-medium">{{ module.name }}</span>
                    <ATag :color="module.scope === 'local' ? 'purple' : 'geekblue'">
                      {{ module.scope === 'local' ? $gettext('Local') : $gettext('Node') }}
                    </ATag>
                    <ATag v-if="module.builtin" color="cyan">
                      {{ $gettext('Built-in') }}
                    </ATag>
                    <ATag v-if="module.mandatory" color="gold">
                      {{ $gettext('Required') }}
                    </ATag>
                    <ATag v-if="module.installed === false" color="default">
                      {{ module.available === false ? $gettext('Unavailable') : $gettext('Not installed') }}
                    </ATag>
                    <ATag v-else :color="module.active ? 'green' : module.enabled ? 'orange' : 'default'">
                      {{ module.active ? $gettext('Active') : module.enabled ? $gettext('Inactive') : $gettext('Disabled') }}
                    </ATag>
                    <ATag color="blue">
                      v{{ module.version }}
                    </ATag>
                    <ATag v-if="module.size">
                      {{ bytesToSize(module.size) }}
                    </ATag>
                    <ATag v-if="module.health" :color="module.health === 'healthy' ? 'green' : 'red'">
                      {{ module.health }}
                    </ATag>
                    <ATag v-if="module.kind">
                      {{ module.kind }}
                    </ATag>
                    <ATag v-if="module.runtime">
                      {{ module.runtime }}
                    </ATag>
                    <ATag v-for="dependency in module.dependencies" :key="dependency" color="orange">
                      {{ dependency }}
                    </ATag>
                    <ATag v-for="capability in module.provides" :key="`provides-${capability}`" color="cyan">
                      {{ $gettext('Provides') }}: {{ capability }}
                    </ATag>
                    <ATag v-for="capability in module.capabilities" :key="`needs-${capability}`" color="geekblue">
                      {{ $gettext('Needs') }}: {{ capability }}
                    </ATag>
                    <ATag v-for="page in module.pages" :key="`page-${page}`" color="blue">
                      {{ $gettext('Page') }}: {{ page }}
                    </ATag>
                    <ATag v-for="permission in module.permissions" :key="permission" color="purple">
                      {{ permission }}
                    </ATag>
                  </div>
                  <div v-if="module.description" class="mt-1 text-sm op-60">
                    {{ module.description }}
                  </div>
                  <div v-if="module.features?.length" class="mt-1 text-xs op-60">
                    {{ $gettext('Features') }}:
                    <span v-for="feature in module.features" :key="feature" class="mr-2">{{ feature }}</span>
                  </div>
                  <div v-if="module.routes?.length" class="mt-1 text-xs op-60">
                    {{ $gettext('Routes') }}:
                    <span v-for="moduleRoute in module.routes" :key="moduleRoute.method + moduleRoute.path" class="mr-2">
                      {{ moduleRoute.method }} {{ moduleRoute.path }}
                    </span>
                  </div>
                  <div v-if="module.menu?.length" class="mt-1 text-xs op-60">
                    {{ $gettext('Menu') }}:
                    <span v-for="item in module.menu" :key="item.path" class="mr-2">{{ item.title }} ({{ item.path }})</span>
                  </div>
                  <div v-if="module.error" class="mt-1 text-xs text-red-500">
                    {{ module.error }}
                  </div>
                </div>
                <AButton
                  v-if="module.installed === false && !module.mandatory"
                  size="small"
                  type="primary"
                  :disabled="module.available === false"
                  :loading="installing[moduleKey(module)]"
                  @click="install(module)"
                >
                  {{ $gettext('Install') }}
                </AButton>
                <AButton
                  v-if="module.installed !== false && (module.settings?.length ?? 0) > 0"
                  size="small"
                  @click="openSettings(module)"
                >
                  {{ $gettext('Settings') }}
                </AButton>
                <AButton v-if="module.installed !== false && !module.builtin" size="small" @click="rollback(module)">
                  {{ $gettext('Rollback') }}
                </AButton>
                <APopconfirm
                  v-if="module.installed !== false && !module.mandatory"
                  :title="uninstallTitle(module)"
                  @confirm="uninstall(module)"
                >
                  <AButton size="small" danger>
                    {{ $gettext('Uninstall') }}
                  </AButton>
                </APopconfirm>
                <AButton v-if="module.installed !== false && module.runtime === 'worker'" size="small" @click="restart(module)">
                  {{ $gettext('Restart Worker') }}
                </AButton>
                <ASwitch
                  v-if="module.installed !== false"
                  :checked="module.enabled"
                  :disabled="module.mandatory"
                  :loading="toggling[moduleKey(module)]"
                  @change="value => toggle(module, Boolean(value))"
                />
              </div>
            </ACard>
          </div>
        </div>
      </ASpin>
      <ACard
        v-if="isLocalScope && Object.keys(capabilities).length"
        class="mt-4"
        :title="$gettext('Capability Resolution')"
        size="small"
        variant="outlined"
      >
        <div class="flex flex-col gap-2">
          <div
            v-for="(state, capability) in capabilities"
            :key="capability"
            class="flex flex-wrap items-center gap-2"
          >
            <span class="font-medium">{{ capability }}</span>
            <ATag :color="state.available ? 'green' : 'default'">
              {{ state.available ? $gettext('Available') : $gettext('Disabled') }}
            </ATag>
            <ATag
              v-for="provider in state.providers"
              :key="`${provider.scope}:${provider.module}`"
              color="blue"
            >
              {{ provider.module }} ({{ provider.scope }})
            </ATag>
          </div>
        </div>
      </ACard>
      <ACard
        v-if="isLocalScope && storageSnapshot"
        class="mt-4"
        :title="$gettext('Module Storage')"
        size="small"
        variant="outlined"
      >
        <div v-if="storageSnapshot.collections.length" class="flex flex-col gap-2">
          <div
            v-for="collection in storageSnapshot.collections"
            :key="collection.collection"
            class="flex flex-wrap items-center gap-2 text-sm"
          >
            <ATag color="cyan">
              {{ collection.collection }}
            </ATag>
            <ATag v-for="operation in collection.operations" :key="operation">
              {{ operation }}
            </ATag>
          </div>
        </div>
        <div v-else class="text-sm op-60">
          {{ $gettext('No storage collections registered') }}
        </div>
        <div v-if="storageSnapshot.grants.length" class="mt-3 flex flex-col gap-2">
          <div
            v-for="grant in storageSnapshot.grants"
            :key="grant.module"
            class="flex flex-wrap items-center gap-2 text-sm"
          >
            <span class="font-medium">{{ grant.module }}</span>
            <ATag v-for="collection in grant.collections" :key="collection" color="blue">
              {{ collection }}
            </ATag>
            <ATag v-if="grant.secrets" color="orange">
              {{ $gettext('Secrets') }}
            </ATag>
          </div>
        </div>
        <AAlert
          v-if="storageSnapshot.missing_grants?.length"
          class="mt-3"
          type="warning"
          show-icon
          :message="$gettext('Grants without a provider: %{grants}', { grants: storageSnapshot.missing_grants.join(', ') })"
        />
      </ACard>
      <ACard v-if="isLocalScope && (auditEvents.length || auditMethod || auditPath || auditSince)" class="mt-4" :title="$gettext('Request Audit')" size="small" variant="outlined">
        <div class="mb-3 flex flex-wrap items-center gap-2">
          <ASelect
            v-model:value="auditMethod"
            size="small"
            allow-clear
            :placeholder="$gettext('Method')"
            :options="auditMethodOptions"
            style="width: 120px"
          />
          <AInput
            v-model:value="auditPath"
            size="small"
            allow-clear
            :placeholder="$gettext('Path contains')"
            style="width: 200px"
          />
          <ADatePicker
            v-model:value="auditSince"
            size="small"
            format="YYYY-MM-DD"
            allow-clear
            :placeholder="$gettext('Since date')"
            :aria-label="$gettext('Since date')"
            style="width: 150px"
          />
          <AButton size="small" :loading="auditLoading" @click="refreshAuditEvents">
            {{ $gettext('Filter') }}
          </AButton>
          <ASelect
            v-model:value="auditFormat"
            size="small"
            :options="auditFormatOptions"
            :aria-label="$gettext('Export format')"
            style="width: 100px"
          />
          <AButton size="small" @click="exportAuditEvents">
            {{ $gettext('Export') }}
          </AButton>
        </div>
        <div
          v-for="event in auditEvents"
          :key="event.request_id || `${event.time}-${event.path}`"
          class="flex flex-wrap items-center gap-3 text-sm"
        >
          <span class="op-60">{{ new Date(event.time).toLocaleString() }}</span>
          <ATag>{{ event.method }}</ATag>
          <span class="break-all">{{ event.path }}</span>
          <ATag v-if="event.status" :color="auditStatusColor(event.status)">
            {{ event.status }}
          </ATag>
          <span v-if="event.user_id" class="op-60">{{ $gettext('User') }}: {{ event.user_id }}</span>
        </div>
      </ACard>
      <ACard v-if="isLocalScope && audits.length" class="mt-4" :title="$gettext('Sensitive Module Audit')" size="small" variant="outlined">
        <div v-for="audit in audits" :key="audit.time + audit.module + audit.action" class="flex flex-wrap items-center gap-3 text-sm">
          <span class="op-60">{{ new Date(audit.time).toLocaleString() }}</span>
          <ATag>{{ audit.module }}</ATag>
          <span>{{ audit.action }}</span>
        </div>
      </ACard>
    </ACard>
    <AModal
      v-model:open="installOpen"
      :title="$gettext('Install Module Artifact')"
      :confirm-loading="installingArtifact"
      :ok-text="$gettext('Install')"
      @ok="installModuleArtifact"
    >
      <AForm layout="vertical">
        <AAlert
          v-if="signatureRequired"
          class="mb-3"
          type="info"
          show-icon
          :message="$gettext('This controller requires a signed manifest.')"
        />
        <AFormItem :label="$gettext('Manifest JSON')">
          <ATextarea v-model:value="installManifest" :rows="6" placeholder="manifest JSON" />
        </AFormItem>
        <AFormItem :label="$gettext('Artifact (base64)')">
          <ATextarea v-model:value="installArtifact" :rows="4" />
        </AFormItem>
        <AFormItem :label="$gettext('Signature (optional)')">
          <AInput v-model:value="installSignature" :placeholder="$gettext('Signature (optional)')" />
        </AFormItem>
      </AForm>
    </AModal>
    <AModal
      v-model:open="settingsOpen"
      :title="settingsModule?.name"
      :confirm-loading="settingsSaving"
      @ok="saveSettings"
    >
      <AForm layout="vertical">
        <AFormItem v-for="setting in settingsSchema" :key="setting.key" :label="setting.title">
          <ASwitch
            v-if="setting.type === 'bool'"
            :checked="settingValue(setting.key) === 'true'"
            @change="value => setSetting(setting.key, value ? 'true' : 'false')"
          />
          <ASelect
            v-else-if="setting.type === 'select'"
            :value="settingValue(setting.key)"
            :options="(setting.options ?? []).map(option => ({ label: option, value: option }))"
            @change="value => setSetting(setting.key, String(value))"
          />
          <AInput
            v-else
            :value="settingValue(setting.key)"
            @change="event => setSetting(setting.key, (event.target as HTMLInputElement).value)"
          />
          <div v-if="setting.description" class="mt-1 text-xs op-60">
            {{ setting.description }}
          </div>
        </AFormItem>
      </AForm>
    </AModal>
  </div>
</template>

<style scoped lang="less">
.module-tree {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.module-tree-row {
  min-width: 0;
}

.module-tree-child {
  padding-left: 12px;
  border-left: 1px solid var(--ant-color-border, rgba(0, 0, 0, 0.06));
}
</style>
