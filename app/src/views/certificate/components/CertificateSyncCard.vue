<script setup lang="ts">
import type { CertSyncStateTone } from '../certSyncStatus'
import type { Cert, CertSyncState, CertSyncStatus } from '@/api/cert'
import type { CosyError } from '@/lib/http'
import { ReloadOutlined } from '@antdv-next/icons'
import cert from '@/api/cert'
import NodeSelector from '@/components/NodeSelector'
import { useSettingsStore } from '@/pinia'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import {
  certSyncDisplayState,
  certSyncStateLabel,
  certSyncStateTone,
  certSyncUnmanagedCount,
  shouldShowCertSyncStatus,
} from '../certSyncStatus'

const props = defineProps<{
  cert?: Cert
  /** Hides the node selector, e.g. for a certificate delegated to the node. */
  hideNodeSelector?: boolean
}>()

const syncNodeIds = defineModel<number[] | undefined>('syncNodeIds')

const { message } = App.useApp()
const settingsStore = useSettingsStore()
const capabilitiesStore = useNodeCapabilitiesStore()

const picking = ref(false)
const hasNodes = computed(() => (syncNodeIds.value?.length ?? 0) > 0)

// A delegated certificate already belongs to that node; its sync targets are
// managed by the issuance record, not by the node selector here.
const showNodeSelector = computed(() => !props.hideNodeSelector && !props.cert?.delegated_node_id)
const cardTitle = computed(() => showNodeSelector.value
  ? $gettext('Sync to other nodes')
  : $gettext('Node sync status'))

// Only a standalone agent holds the files this instance pushes, and only for
// a certificate that belongs to it. A full instance and a legacy agent serve
// the files themselves, so there is nothing to compare.
const nodeId = computed(() => settingsStore.node.id)
const nodeName = computed(() => settingsStore.node.name || `#${nodeId.value}`)
const showStatus = computed(() => shouldShowCertSyncStatus(capabilitiesStore.currentInfo, props.cert, nodeId.value))

const status = ref<CertSyncStatus>()
const statusError = ref<CosyError>()
const statusLoading = ref(false)
const resyncing = ref(false)

const displayState = computed(() => certSyncDisplayState(status.value, statusError.value?.httpStatus))
const STATE_COLORS: Record<CertSyncStateTone, string> = {
  success: 'green',
  warning: 'orange',
  error: 'red',
  default: 'default',
}
const stateColor = computed(() => STATE_COLORS[displayState.value
  ? certSyncStateTone(displayState.value)
  : 'default'])
const unmanagedCount = computed(() => certSyncUnmanagedCount(status.value))

// Keeps the last answer of the previous certificate from lingering while the
// editor moves on to another record.
let statusSeq = 0

async function loadStatus() {
  if (!showStatus.value) {
    status.value = undefined
    statusError.value = undefined
    return
  }

  const target = props.cert!.id
  const seq = ++statusSeq
  statusLoading.value = true
  try {
    const r = await cert.get_sync_status(nodeId.value, target)
    if (seq === statusSeq) {
      status.value = r
      statusError.value = undefined
    }
  }
  catch (e) {
    if (seq === statusSeq) {
      status.value = undefined
      statusError.value = e as CosyError
    }
  }
  finally {
    if (seq === statusSeq)
      statusLoading.value = false
  }
}

watch(showStatus, loadStatus, { immediate: true })

async function resync() {
  const target = props.cert?.id
  if (!target)
    return

  resyncing.value = true
  try {
    await cert.resync(nodeId.value, target)
    message.success($gettext('Certificate synchronization requested'))
    await loadStatus()
  }
  catch (e) {
    message.error((e as CosyError)?.message || $gettext('Failed to synchronize the certificate'))
  }
  finally {
    resyncing.value = false
  }
}

const stateDescriptions: Partial<Record<CertSyncState, () => string>> = {
  synced: () => $gettext('The files on the node match the copy kept here.'),
  drift: () => $gettext('The files on the node differ from the copy kept here. Sync now pushes the copy kept here again.'),
  missing: () => $gettext('The node has no file for this certificate. Sync now delivers it.'),
  unmanaged: () => $gettext('The node holds certificates this instance does not manage.'),
  offline: () => $gettext('The node is unreachable. The certificate is still kept here and can be synced once the node is back.'),
}

function stateDescription(state: CertSyncState | undefined) {
  return state
    ? stateDescriptions[state]?.()
    : undefined
}
</script>

<template>
  <ACard size="small" :title="cardTitle">
    <template v-if="showNodeSelector && !hasNodes && !picking" #extra>
      <AButton type="link" size="small" class="px-0" @click="picking = true">
        {{ $gettext('Select nodes') }}
      </AButton>
    </template>
    <template v-if="showNodeSelector">
      <p v-if="!hasNodes && !picking" class="sync-empty">
        {{ $gettext('Only kept on this node.') }}
      </p>
      <NodeSelector
        v-else
        v-model:target="syncNodeIds"
        hidden-local
      />
    </template>

    <div
      v-if="showStatus"
      class="cert-sync-status"
      :class="{ 'cert-sync-status--spaced': showNodeSelector }"
    >
      <div class="cert-sync-head">
        <span class="cert-sync-title">{{ $gettext('Node files') }}</span>
        <ATag v-if="displayState" :color="stateColor">
          {{ $gettext(certSyncStateLabel(displayState)) }}
        </ATag>
        <ASpin v-else-if="statusLoading" size="small" />
        <span class="cert-sync-node">{{ $gettext('Node: %{node}', { node: nodeName }) }}</span>
        <AButton
          type="link"
          size="small"
          :loading="resyncing"
          @click="resync"
        >
          <template #icon>
            <ReloadOutlined />
          </template>
          {{ $gettext('Sync now') }}
        </AButton>
        <AButton
          type="link"
          size="small"
          :loading="statusLoading"
          :aria-label="$gettext('Refresh')"
          @click="loadStatus"
        >
          <template #icon>
            <ReloadOutlined />
          </template>
        </AButton>
      </div>

      <p v-if="displayState && stateDescription(displayState)" class="cert-sync-message">
        {{ stateDescription(displayState) }}
      </p>
      <p v-else-if="statusError" class="cert-sync-message">
        {{ statusError.message }}
      </p>

      <p v-if="unmanagedCount > 0" class="cert-sync-message">
        {{ $gettext('The node also holds %{count} certificate(s) this instance does not manage.', { count: unmanagedCount }) }}
      </p>

      <div
        v-if="displayState === 'drift' && (status?.controller?.cert_path || status?.agent?.ssl_certificate_path)"
        class="cert-sync-paths"
      >
        <div v-if="status?.controller?.cert_path">
          <span class="cert-sync-label">{{ $gettext('This instance') }}</span>
          <code>{{ status.controller.cert_path }}</code>
        </div>
        <div v-if="status?.agent?.ssl_certificate_path">
          <span class="cert-sync-label">{{ $gettext('Node') }}</span>
          <code>{{ status.agent.ssl_certificate_path }}</code>
        </div>
      </div>
    </div>
  </ACard>
</template>

<style scoped lang="less">
.sync-empty {
  margin: 0;
  color: var(--ant-color-text-secondary);
}

.cert-sync-status--spaced {
  margin-top: 16px;
  padding-top: 16px;
  border-top: 1px solid var(--ant-color-split);
}

.cert-sync-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px;
}

.cert-sync-title {
  font-weight: 600;
}

.cert-sync-node {
  color: var(--ant-color-text-secondary);
  font-size: 13px;
}

.cert-sync-message {
  margin: 6px 0 0;
  color: var(--ant-color-text-secondary);
  font-size: 13px;
}

.cert-sync-paths {
  display: flex;
  flex-direction: column;
  gap: 4px;
  margin-top: 8px;
  font-size: 12px;
  overflow-wrap: anywhere;

  code {
    margin-inline-start: 6px;
  }
}

.cert-sync-label {
  color: var(--ant-color-text-tertiary);
}
</style>
