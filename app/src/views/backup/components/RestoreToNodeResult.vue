<script setup lang="ts">
import type { TableColumnType } from 'antdv-next'
import type { RestoreNodeControlResult, RestoreNodeImportTable, RestoreToNodeResponse } from '@/api/backup'

const props = defineProps<{
  result: RestoreToNodeResponse
}>()

const importResult = computed(() => props.result.import)

const trustLabel = computed(() => props.result.trust_level === 'portable'
  ? $gettext('Portable')
  : $gettext('Current server'))

// A portable backup comes from another instance: its encrypted values were
// cleared and cannot be used here.
const trustColor = computed(() => props.result.trust_level === 'portable'
  ? 'warning'
  : 'success')

const tableColumns: TableColumnType[] = [
  {
    title: $gettext('Table'),
    dataIndex: 'table',
    key: 'table',
  },
  {
    title: $gettext('Inserted'),
    dataIndex: 'inserted',
    key: 'inserted',
    width: 100,
  },
  {
    title: $gettext('Skipped'),
    dataIndex: 'skipped',
    key: 'skipped',
    width: 100,
  },
  {
    title: $gettext('Failed'),
    dataIndex: 'failed',
    key: 'failed',
    width: 100,
  },
  {
    title: $gettext('Notes'),
    key: 'notes',
  },
]

const certFileGroups = computed(() => {
  const files = importResult.value?.cert_files
  return [
    {
      key: 'copied',
      label: $gettext('Copied'),
      files: files?.copied ?? [],
    },
    {
      key: 'skipped',
      label: $gettext('Skipped'),
      files: files?.skipped ?? [],
    },
    {
      key: 'failed',
      label: $gettext('Failed'),
      files: files?.failed ?? [],
    },
  ]
})

function controlMessage(control?: RestoreNodeControlResult): string {
  return control?.message ?? ''
}

function tableRowKey(record: RestoreNodeImportTable): string {
  return record.table
}
</script>

<template>
  <div class="border-t border-gray-200 pt-4 dark:border-gray-700">
    <div class="mb-3 flex flex-wrap items-center gap-2">
      <span class="font-medium">{{ $gettext('Trust level') }}:</span>
      <ATag :color="trustColor">
        {{ trustLabel }}
      </ATag>
    </div>

    <div v-if="importResult">
      <div class="mb-2 font-medium">
        {{ $gettext('Import into this controller') }}
      </div>
      <ATable
        :columns="tableColumns"
        :data-source="importResult.tables"
        :pagination="false"
        :row-key="tableRowKey"
        size="small"
        :scroll="{ x: 'max-content' }"
      >
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'notes'">
            <ul v-if="record.notes?.length" class="m-0 pl-4 text-xs">
              <li v-for="(note, index) in record.notes" :key="index">
                {{ note }}
              </li>
            </ul>
            <span v-else class="text-gray-400">{{ $gettext('None') }}</span>
          </template>
        </template>
      </ATable>

      <div v-if="importResult.cleared_columns.length" class="mt-3">
        <div class="mb-1 font-medium">
          {{ $gettext('Cleared columns') }}
        </div>
        <div class="flex flex-wrap gap-1">
          <ATag v-for="column in importResult.cleared_columns" :key="column">
            {{ column }}
          </ATag>
        </div>
      </div>

      <div class="mt-3">
        <div class="mb-1 font-medium">
          {{ $gettext('Certificate files') }}
        </div>
        <div
          v-for="group in certFileGroups"
          :key="group.key"
          class="flex flex-wrap items-center gap-1 text-sm"
        >
          <span class="text-gray-500">{{ group.label }} ({{ group.files.length }}):</span>
          <ATag v-for="file in group.files" :key="file">
            {{ file }}
          </ATag>
          <span v-if="!group.files.length" class="text-gray-400">{{ $gettext('None') }}</span>
        </div>
      </div>
    </div>

    <div v-if="result.nodes.length" class="mt-4">
      <div class="mb-2 font-medium">
        {{ $gettext('Node results') }}
      </div>
      <ADescriptions
        v-for="node in result.nodes"
        :key="node.node_id"
        class="mb-3"
        :column="1"
        size="small"
        bordered
        :title="node.name"
      >
        <ADescriptionsItem :label="$gettext('Status')">
          <ATag :color="node.success ? 'success' : 'error'">
            {{ node.success ? $gettext('Success') : $gettext('Failed') }}
          </ATag>
        </ADescriptionsItem>
        <ADescriptionsItem v-if="node.conf_dir" :label="$gettext('Configuration directory')">
          <span class="font-mono text-xs">{{ node.conf_dir }}</span>
        </ADescriptionsItem>
        <ADescriptionsItem v-if="node.excluded?.length" :label="$gettext('Excluded entries')">
          <div class="flex flex-wrap gap-1">
            <ATag v-for="entry in node.excluded" :key="entry">
              {{ entry }}
            </ATag>
          </div>
        </ADescriptionsItem>
        <ADescriptionsItem v-if="node.test" :label="$gettext('Test output')">
          <pre class="m-0 max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-gray-50 p-2 text-xs dark:bg-trueGray-800">{{ controlMessage(node.test) }}</pre>
        </ADescriptionsItem>
        <ADescriptionsItem v-if="node.reload" :label="$gettext('Reload output')">
          <pre class="m-0 max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-gray-50 p-2 text-xs dark:bg-trueGray-800">{{ controlMessage(node.reload) }}</pre>
        </ADescriptionsItem>
        <ADescriptionsItem v-if="node.error" :label="$gettext('Error')">
          <span class="break-all text-red-500">{{ node.error }}</span>
        </ADescriptionsItem>
      </ADescriptions>
    </div>
  </div>
</template>
