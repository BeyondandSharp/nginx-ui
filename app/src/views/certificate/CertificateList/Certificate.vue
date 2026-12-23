<script setup lang="tsx">
import type { Cert, CertListCounts, CertListFilter, DiscoveredCertificatePair } from '@/api/cert'
import type { CertAdvisoryCounts, CertAdvisorySeverity } from '@/api/cert_advisory'
import { ReloadOutlined, SafetyCertificateOutlined, SearchOutlined } from '@antdv-next/icons'
import { useMediaQuery, watchDebounced } from '@vueuse/core'
import { message, Tag } from 'antdv-next'
import cert from '@/api/cert'
import certAdvisory from '@/api/cert_advisory'
import { useReadOnly } from '@/composables/useReadOnly'
import { useGlobalStore, useSettingsStore } from '@/pinia'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import { certListRenewalDisplay, certListScope, certRenewalDisplayLabel, isStandaloneAgentInfo } from '../agentNode'
import { worstSeverity } from '../certAdvisory'
import { isAcmeCert } from '../certState'
import CertAdvisoryGuide from '../components/advisory/CertAdvisoryGuide.vue'
import WildcardCertificate from '../components/DNSIssueCertificate.vue'
import RetryCert from '../components/RetryCert.vue'
import { certListColumns, certListNarrowColumns } from './listColumns'

const { isReadOnly } = useReadOnly()

const refWildcard = ref()
const router = useRouter()

// ---- List ------------------------------------------------------------------

const rows = ref<Cert[]>([])
const loading = ref(false)
const keyword = ref('')
const filter = ref<CertListFilter>('all')
const page = ref(1)
const pageSize = ref(20)
const total = ref(0)

// A standalone agent only holds the certificates the controller manages for
// it, so the list asks for that scope by default and offers the full list
// through the toggle. Every other caller keeps the controller default (all).
const settingsStore = useSettingsStore()
const capabilitiesStore = useNodeCapabilitiesStore()
const isStandaloneAgent = computed(() => isStandaloneAgentInfo(capabilitiesStore.currentInfo))
// The advisory endpoints live on the controller; a standalone agent does not
// dispatch them, so the migration guide stays hidden there.
const canUseAdvisories = computed(() => !isStandaloneAgent.value)
const showAllCertificates = ref(false)
const listScope = computed(() => certListScope(isStandaloneAgent.value, showAllCertificates.value))

const counts = ref<CertListCounts>({
  all: 0,
  expiring: 0,
  failed: 0,
  expired: 0,
  needs_action: 0,
})

function countOf(value: CertListFilter) {
  return value === 'advisory'
    ? counts.value.needs_action
    : counts.value[value]
}

let listSeq = 0

async function loadList() {
  const seq = ++listSeq
  loading.value = true
  try {
    const r = await cert.get_overview_list({
      page: page.value,
      page_size: pageSize.value,
      keyword: keyword.value.trim() || undefined,
      state: filter.value === 'all'
        ? undefined
        : filter.value,
      with_counts: true,
      scope: listScope.value,
    })
    if (seq !== listSeq)
      return
    rows.value = r.data ?? []
    total.value = r.pagination?.total ?? rows.value.length
    if (r.counts)
      counts.value = r.counts
  }
  finally {
    if (seq === listSeq)
      loading.value = false
  }
}

function refresh() {
  void loadList()
  void loadAdvisoryCounts()
}

// ---- Migration guide -------------------------------------------------------

// Findings, the node level one included, so the entry shows even when no
// certificate is affected.
const advisoryCounts = ref<CertAdvisoryCounts>({
  needs_action: 0,
  ignored: 0,
})
const advisorySeverity = ref<CertAdvisorySeverity>()
const guideOpen = ref(false)
const guideCertId = ref<number>()

async function loadAdvisoryCounts() {
  if (!canUseAdvisories.value)
    return
  try {
    const r = await certAdvisory.get_list()
    advisoryCounts.value = r.counts
    advisorySeverity.value = worstSeverity(r.findings.filter(f => !f.ignored))
  }
  catch {
    // The request layer already shows the error.
  }
}

const showGuideEntry = computed(() => canUseAdvisories.value
  && (advisoryCounts.value.needs_action > 0
    || advisoryCounts.value.ignored > 0
    || counts.value.needs_action > 0))

function openGuide(record?: Cert) {
  if (!canUseAdvisories.value)
    return
  guideCertId.value = record?.id
  guideOpen.value = true
}

watch(filter, () => {
  page.value = 1
  void loadList()
})

watch(listScope, () => {
  page.value = 1
  void loadList()
})

watchDebounced(keyword, () => {
  page.value = 1
  void loadList()
}, { debounce: 300 })

onMounted(async () => {
  // The route guard normally loaded this already; asking again is free and
  // makes the first request carry the right scope on a cold page load.
  await capabilitiesStore.load(settingsStore.node.id)
  await loadList()
  void loadAdvisoryCounts()
})

const filterOptions = computed(() => [
  {
    value: 'all',
    label: $gettext('All'),
  },
  {
    value: 'expiring',
    label: $gettext('Expiring soon'),
  },
  {
    value: 'failed',
    label: $gettext('Renewal failed'),
  },
  {
    value: 'expired',
    label: $gettext('Expired'),
  },
  ...(canUseAdvisories.value
    ? [
        {
          value: 'advisory',
          label: $gettext('Needs action'),
        },
      ]
    : []),
])

const pagination = computed(() => ({
  current: page.value,
  pageSize: pageSize.value,
  total: total.value,
  showSizeChanger: true,
  size: 'small' as const,
  onChange: (next: number, size: number) => {
    page.value = next
    pageSize.value = size
    void loadList()
  },
}))

function editCert(record: Cert) {
  router.push(`/certificates/${record.id}`)
}

// A certificate delivered to the standalone agent by this instance is not
// renewed by the node, so the list names the delivery instead of its ACME
// settings. The full list can also hold certificates of other nodes, which
// keep their own renewal method.
function renderRenewalMethod(record: Cert) {
  const display = certListRenewalDisplay(
    isStandaloneAgent.value,
    record,
    settingsStore.node.id,
    listScope.value,
  )
  return certRenewalDisplayLabel(display, record.renewal_method, record.dns_provider)
}

const isNarrow = useMediaQuery('(max-width: 575px)')

// Computed, so the titles follow a language switch.
const tableColumns = computed(() => isNarrow.value
  ? certListNarrowColumns(editCert, canUseAdvisories.value ? openGuide : undefined)
  : certListColumns(editCert, canUseAdvisories.value ? openGuide : undefined, renderRenewalMethod))

const globalStore = useGlobalStore()

const { processingStatus } = storeToRefs(globalStore)

const discoveryVisible = ref(false)
const discoveryLoading = ref(false)
const discoveryImporting = ref(false)
const discoveryCandidates = ref<DiscoveredCertificatePair[]>([])
const selectedDiscoveryKeys = ref<string[]>([])

function discoveryRowKey(record: DiscoveredCertificatePair) {
  return record.fingerprint || `${record.ssl_certificate_path}|${record.ssl_certificate_key_path}`
}

const discoveryRowSelection = computed(() => ({
  selectedRowKeys: selectedDiscoveryKeys.value,
  onChange: (keys: (string | number)[]) => {
    selectedDiscoveryKeys.value = keys.map(String)
  },
}))

const discoveryColumns = computed(() => [
  {
    title: $gettext('Name'),
    dataIndex: 'name',
  },
  {
    title: $gettext('Type'),
    render: () => (
      <Tag variant="filled" color="purple">
        {$gettext('General Certificate')}
      </Tag>
    ),
  },
  {
    title: $gettext('SSL Certificate Path'),
    dataIndex: 'ssl_certificate_path',
    ellipsis: true,
  },
  {
    title: $gettext('SSL Certificate Key Path'),
    dataIndex: 'ssl_certificate_key_path',
    ellipsis: true,
  },
  {
    title: $gettext('Not After'),
    render: (_value: unknown, record: DiscoveredCertificatePair) => {
      return record.certificate_info?.not_after ?? '-'
    },
  },
])

async function scanDiscoveredCertificates() {
  discoveryLoading.value = true
  try {
    const result = await cert.discover_new({
      new_only: true,
    })
    discoveryCandidates.value = result.candidates ?? []
    selectedDiscoveryKeys.value = discoveryCandidates.value.map(discoveryRowKey)
  }
  catch (error) {
    console.error(error)
    message.error($gettext('Failed to scan certificates'))
  }
  finally {
    discoveryLoading.value = false
  }
}

async function openDiscovery() {
  discoveryVisible.value = true
  await scanDiscoveredCertificates()
}

async function importSelectedDiscoveredCerts() {
  const selected = new Set(selectedDiscoveryKeys.value)
  const candidates = discoveryCandidates.value.filter(item => selected.has(discoveryRowKey(item)))
  if (!candidates.length) {
    message.warning($gettext('Please select at least one certificate'))
    return
  }

  discoveryImporting.value = true
  try {
    for (const item of candidates) {
      await cert.import_existing({
        name: item.name,
        ssl_certificate_path: item.ssl_certificate_path,
        ssl_certificate_key_path: item.ssl_certificate_key_path,
        key_type: item.key_type,
      })
    }
    message.success($gettext('Import successfully'))
    discoveryVisible.value = false
    refresh()
  }
  catch (error) {
    console.error(error)
    message.error($gettext('Failed to import certificate'))
  }
  finally {
    discoveryImporting.value = false
  }
}
</script>

<template>
  <ACard :title="$gettext('Certificates')">
    <template #extra>
      <AFlex wrap>
        <!-- Scanning this controller's ssl directory says nothing about the
             certificates a standalone agent holds, so the action is hidden. -->
        <AButton v-if="!isReadOnly && !isStandaloneAgent" type="link" size="small" @click="openDiscovery">
          {{ $gettext('Discover') }}
        </AButton>

        <AButton v-if="!isReadOnly" type="link" size="small" @click="$router.push('/certificates/import')">
          {{ $gettext('Import') }}
        </AButton>

        <AButton
          v-if="!isReadOnly"
          type="link"
          size="small"
          :disabled="processingStatus.auto_cert_processing"
          @click="() => refWildcard.open()"
        >
          {{ $gettext('Issue certificate') }}
        </AButton>
      </AFlex>
    </template>

    <AAlert
      v-if="isStandaloneAgent"
      class="mb-4"
      type="info"
      show-icon
      :title="$gettext('Certificates of this node are issued and renewed by this instance.')"
    >
      <template #description>
        <p class="mb-0">
          {{ $gettext('Issue or import a certificate here and it is delivered to the node. Certificates placed on the node outside this instance are not listed.') }}
        </p>
      </template>
    </AAlert>

    <div class="cert-toolbar">
      <AInput
        v-model:value="keyword"
        class="cert-search"
        :placeholder="$gettext('Search by name or domain')"
        allow-clear
      >
        <template #prefix>
          <SearchOutlined class="cert-muted" />
        </template>
      </AInput>
      <ACheckbox v-if="isStandaloneAgent" v-model:checked="showAllCertificates">
        {{ $gettext('Show all certificates') }}
      </ACheckbox>
      <div class="cert-filter">
        <ASegmented v-model:value="filter" :options="filterOptions">
          <template #labelRender="option">
            <span>
              {{ option.label }}
              <span class="cert-filter-count">{{ countOf(option.value as CertListFilter) }}</span>
            </span>
          </template>
        </ASegmented>
      </div>
      <AButton
        v-if="showGuideEntry"
        class="cert-guide-entry"
        :aria-label="$gettext('Migration guide')"
        @click="openGuide()"
      >
        <template #icon>
          <SafetyCertificateOutlined />
        </template>
        <span class="certificate-action-label">{{ $gettext('Migration guide') }}</span>
        <ABadge
          v-if="advisoryCounts.needs_action > 0"
          class="ms-2"
          size="small"
          :color="advisorySeverity === 'error' ? undefined : 'var(--ant-color-warning)'"
          :count="advisoryCounts.needs_action"
        />
      </AButton>
      <AButton class="cert-refresh" :aria-label="$gettext('Reload')" :loading="loading" @click="refresh">
        <template #icon>
          <ReloadOutlined />
        </template>
      </AButton>
    </div>

    <ATable
      :columns="tableColumns"
      :data-source="rows"
      :loading="loading"
      :pagination="pagination"
      :scroll="isNarrow ? undefined : { x: 1000 }"
      row-key="id"
      size="middle"
    >
      <template #bodyCell="{ column, record }">
        <AFlex v-if="column.key === 'actions'" justify="flex-end" gap="small">
          <RetryCert
            v-if="!isReadOnly && (record as Cert).renewal_failed && isAcmeCert(record as Cert)"
            :cert="record as Cert"
            @retried="refresh"
          />
          <AButton type="link" size="small" @click="editCert(record as Cert)">
            {{ $gettext('Edit') }}
          </AButton>
        </AFlex>
      </template>
    </ATable>
    <WildcardCertificate
      ref="refWildcard"
      @issued="refresh"
    />
    <CertAdvisoryGuide
      v-if="canUseAdvisories"
      v-model:open="guideOpen"
      v-model:focus-cert-id="guideCertId"
      @changed="refresh"
    />
    <AModal
      v-model:open="discoveryVisible"
      :title="$gettext('Discover Certificates')"
      :ok-text="$gettext('Import selected')"
      :confirm-loading="discoveryImporting"
      :ok-button-props="{ disabled: selectedDiscoveryKeys.length === 0 }"
      width="900px"
      @ok="importSelectedDiscoveredCerts"
    >
      <div class="mb-4 flex justify-end">
        <AButton
          :loading="discoveryLoading"
          @click="scanDiscoveredCertificates"
        >
          {{ $gettext('Scan') }}
        </AButton>
      </div>
      <ATable
        :columns="discoveryColumns"
        :data-source="discoveryCandidates"
        :loading="discoveryLoading"
        :row-key="discoveryRowKey"
        :row-selection="discoveryRowSelection"
        :pagination="false"
        size="small"
      />
    </AModal>
  </ACard>
</template>

<style lang="less" scoped>
.cert-toolbar {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 12px;
  margin-bottom: 16px;
}

.cert-search {
  width: 260px;
  max-width: 100%;
}

.cert-filter {
  max-width: 100%;
  overflow-x: auto;
}

.cert-filter-count {
  margin-inline-start: 4px;
  color: var(--ant-color-text-tertiary);
}

.cert-guide-entry {
  margin-inline-start: auto;
}

.cert-guide-entry + .cert-refresh {
  margin-inline-start: 0;
}

.cert-refresh {
  margin-inline-start: auto;
}

:deep(.cert-advisory-mark) {
  display: inline-flex;
  font-size: 14px;
  cursor: pointer;
}

.cert-muted {
  color: var(--ant-color-text-quaternary);
}

:deep(.cert-name) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 6px;
  min-width: 0;
}

:deep(.cert-domains) {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
}

:deep(.cert-state) {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

:deep(.cert-state-dot) {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: currentColor;
}

@media (max-width: 600px) {
  .certificate-action-label {
    display: none;
  }

  .cert-search {
    width: 100%;
  }
}

:deep(.cert-narrow-meta) {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px 12px;
  margin-top: 2px;
  font-size: 12px;
}

:deep(.cert-narrow-expiry) {
  color: var(--ant-color-text-tertiary);
}
</style>
