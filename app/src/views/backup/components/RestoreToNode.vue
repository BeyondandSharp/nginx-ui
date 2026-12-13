<script setup lang="ts">
import type { UploadFile } from 'antdv-next'
import type { RestoreToNodeOptions, RestoreToNodeResponse } from '@/api/backup'
import type { AnalyticNode } from '@/api/node'
import { InboxOutlined } from '@antdv-next/icons'
import { restoreToNode } from '@/api/backup'
import nodeApi from '@/api/node'
import { getErrorMessage } from '@/lib/http'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import RestoreToNodeResult from './RestoreToNodeResult.vue'

interface RestoreTargetNode {
  id: number
  name: string
  status: boolean
  /**
   * False only when the agent reports a capability list without `restore`.
   * Unknown capabilities stay selectable so an older controller still tries
   * and reports the refusal per node.
   */
  supportsRestore: boolean
}

const { message } = useGlobalApp()
const capabilitiesStore = useNodeCapabilitiesStore()

const uploadFiles = ref<UploadFile[]>([])
const nodes = ref<AnalyticNode[]>([])
const isLoadingNodes = ref(false)
const isRestoring = ref(false)
const result = ref<RestoreToNodeResponse | null>(null)
const restoreError = ref('')

const formModel = reactive({
  securityToken: '',
  nodeIds: [] as number[],
  restoreNginx: true,
  importNginxUi: true,
})

// A restore replaces /etc/nginx on the node, so only standalone agents can be
// targeted. Full Nginx UI nodes and legacy protocol-1 agents are left out.
// An unknown classification is kept: the controller re-checks every node and
// reports the refusal per node.
const targetNodes = computed<RestoreTargetNode[]>(() => nodes.value.flatMap(node => {
  const info = capabilitiesStore.getInfo(node.id)
  const agentMode = node.agent_mode ?? info?.agent_mode
  const agentProtocol = node.agent_protocol ?? info?.agent_protocol ?? 0

  if (agentMode === false || (agentMode === true && agentProtocol < 2))
    return []

  const capabilities = info?.capabilities
  return [
    {
      id: node.id,
      name: node.name,
      status: node.status,
      supportsRestore: !Array.isArray(capabilities)
        || capabilities.includes('restore'),
    },
  ]
}))

const selectableNodes = computed(() => targetNodes.value.filter(node => node.supportsRestore))
const unsupportedNodes = computed(() => targetNodes.value.filter(node => !node.supportsRestore))

const nodeOptions = computed(() => selectableNodes.value.map(node => ({
  label: node.status
    ? node.name
    : `${node.name} (${$gettext('Offline')})`,
  value: node.id,
})))

async function loadNodes() {
  isLoadingNodes.value = true
  try {
    // The card manages the controller's nodes, so read the local list even
    // while a remote node is selected.
    nodes.value = await nodeApi.getLocalList()
    // The node list does not carry capability details. A failed lookup is not
    // fatal: the node stays selectable and the controller reports it.
    await Promise.all(nodes.value
      .filter(node => node.agent_mode !== false)
      .map(node => capabilitiesStore.load(node.id)))
  }
  catch (error) {
    console.error('Failed to load nodes:', error)
    restoreError.value = getErrorMessage(error, $gettext('Failed to load the node list'))
  }
  finally {
    isLoadingNodes.value = false
  }
}

onMounted(loadNodes)

function handleBeforeUpload(file: File) {
  const isZip = file.name.toLowerCase().endsWith('.zip')
  if (!isZip) {
    message.error($gettext('Only zip files are allowed'))
    uploadFiles.value = []
    return
  }

  const uploadFile = {
    uid: Date.now().toString(),
    name: file.name,
    status: 'done',
    size: file.size,
    type: file.type,
    originFileObj: file,
  } as UploadFile

  uploadFiles.value = [uploadFile]

  return false
}

function handleRemove() {
  uploadFiles.value = []
}

async function doRestore() {
  restoreError.value = ''

  if (uploadFiles.value.length === 0) {
    message.warning($gettext('Please select a backup file'))
    return
  }

  if (!formModel.securityToken) {
    message.warning($gettext('Please enter the security token'))
    return
  }

  if (!formModel.restoreNginx && !formModel.importNginxUi) {
    message.warning($gettext('Enable at least one of the two actions to continue.'))
    return
  }

  if (formModel.restoreNginx && formModel.nodeIds.length === 0) {
    message.warning($gettext('Please select at least one node to push the nginx configuration to.'))
    return
  }

  const uploadedFile = uploadFiles.value[0]
  if (!uploadedFile.originFileObj) {
    message.error($gettext('Invalid file object'))
    return
  }

  const options: RestoreToNodeOptions = {
    backup_file: uploadedFile.originFileObj,
    security_token: formModel.securityToken,
    node_ids: formModel.restoreNginx
      ? formModel.nodeIds
      : [],
    restore_nginx: formModel.restoreNginx,
    import_nginx_ui: formModel.importNginxUi,
  }

  try {
    isRestoring.value = true
    const data = await restoreToNode(options)
    result.value = data

    // Some nodes and rows may fail while the request itself succeeds, and the
    // result view then carries the details. Keep the toast honest.
    const hasFailures = data.nodes.some(node => !node.success)
      || (data.import?.tables.some(table => table.failed > 0) ?? false)
      || (data.import?.cert_files.failed.length ?? 0) > 0

    if (hasFailures)
      message.warning($gettext('Restore to node completed with failures'))
    else
      message.success($gettext('Restore to node completed'))
  }
  catch (error) {
    console.error('Restore to node failed:', error)
    result.value = null
    restoreError.value = getErrorMessage(error, $gettext('Restore to node failed'))
  }
  finally {
    isRestoring.value = false
  }
}
</script>

<template>
  <ACard :title="$gettext('Restore to Node')" variant="borderless">
    <AAlert
      show-icon
      type="info"
      :title="$gettext('Restore a backup onto standalone agent nodes and/or import its Nginx UI data into this controller. The nginx configuration and app.ini of this controller are not changed.')"
      class="mb-4"
    />

    <AUploadDragger
      :file-list="uploadFiles"
      :multiple="false"
      :max-count="1"
      accept=".zip"
      :before-upload="handleBeforeUpload"
      @remove="handleRemove"
    >
      <p class="ant-upload-drag-icon">
        <InboxOutlined />
      </p>
      <p class="ant-upload-text">
        {{ $gettext('Click or drag backup file to this area to upload') }}
      </p>
      <p class="ant-upload-hint">
        {{ $gettext('Supported file type: .zip') }}
      </p>
    </AUploadDragger>

    <AForm
      :model="formModel"
      layout="vertical"
      class="mt-4"
    >
      <AFormItem :label="$gettext('Security Token')">
        <AInput
          v-model:value="formModel.securityToken"
          :placeholder="$gettext('Please enter the security token received during backup')"
        />
      </AFormItem>

      <AFormItem
        :label="$gettext('Target Nodes')"
        :required="formModel.restoreNginx"
      >
        <ASelect
          v-model:value="formModel.nodeIds"
          mode="multiple"
          show-search
          option-filter-prop="label"
          max-tag-count="responsive"
          :options="nodeOptions"
          :loading="isLoadingNodes"
          :disabled="!formModel.restoreNginx"
          :placeholder="$gettext('Select standalone agent nodes')"
        />
        <div v-if="unsupportedNodes.length" class="mt-1 text-sm text-gray-500">
          {{ $gettext('Nodes whose agent does not support restore are not selectable: %{nodes}', { nodes: unsupportedNodes.map(node => node.name).join(', ') }) }}
        </div>
      </AFormItem>

      <AAlert
        v-if="!isLoadingNodes && targetNodes.length === 0"
        show-icon
        type="info"
        :title="$gettext('No standalone agent node is available. Register an agent node before restoring to a node.')"
        class="mb-4"
      />

      <AFormItem>
        <div class="flex items-center gap-2">
          <ASwitch v-model:checked="formModel.restoreNginx" />
          <span>{{ $gettext('Push the nginx configuration to the selected nodes') }}</span>
        </div>
        <div class="text-gray-500 mt-1 text-sm">
          {{ $gettext('The /etc/nginx directory of each selected node is replaced as a whole: files that are missing from the backup are deleted. The node is rolled back if nginx -t or the reload fails.') }}
        </div>
      </AFormItem>

      <AFormItem>
        <div class="flex items-center gap-2">
          <ASwitch v-model:checked="formModel.importNginxUi" />
          <span>{{ $gettext('Import the Nginx UI data into this controller') }}</span>
        </div>
        <div class="text-gray-500 mt-1 text-sm">
          {{ $gettext('Import only adds records to this controller. Existing controller records are kept: conflicting records from the backup are skipped, and encrypted values from the source instance are cleared.') }}
        </div>
      </AFormItem>

      <AFormItem>
        <AButton type="primary" :loading="isRestoring" @click="doRestore">
          {{ $gettext('Start Restore to Node') }}
        </AButton>
      </AFormItem>
    </AForm>

    <AAlert
      v-if="restoreError"
      show-icon
      type="error"
      :title="restoreError"
      class="mt-4"
    />

    <RestoreToNodeResult
      v-if="result"
      class="mt-4"
      :result="result"
    />
  </ACard>
</template>
