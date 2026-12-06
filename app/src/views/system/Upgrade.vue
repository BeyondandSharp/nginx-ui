<script setup lang="ts">
import type { SelectProps } from 'antdv-next'
import type { Ref } from 'vue'
import type { ReleaseInfo } from '@/api/upgrade'
import dayjs from 'dayjs'

import { marked } from 'marked'
import upgrade from '@/api/upgrade'
import { TwoFACancelledError } from '@/components/TwoFA/use2FAModal'
import { useUpgrade } from '@/composables/useUpgrade'
import { isAgentUpgradeBlocked, isSameReleaseVersion, mentionsUpgradeRollback } from '@/lib/upgrade'
import { useSettingsStore } from '@/pinia'
import { useNodeAvailabilityStore } from '@/pinia/moudule/nodeAvailability'
import { useNodeCapabilitiesStore } from '@/pinia/moudule/nodeCapabilities'
import version from '@/version.json'

const route = useRoute()
const upgrader = useUpgrade()
const settingsStore = useSettingsStore()
const capabilitiesStore = useNodeCapabilitiesStore()
const availabilityStore = useNodeAvailabilityStore()
const upgrading = ref(false)
const data = ref<ReleaseInfo>({} as ReleaseInfo)
const lastCheck = ref('')
const loading = ref(false)
const availableChannels = ['stable', 'prerelease', 'dev'] as const

// A standalone agent runs its own build. Its current version and pairing state
// therefore come from the controller responses instead of the local build.
const isAgent = computed(() => capabilitiesStore.isAgent)
const selectedNode = computed(() => availabilityStore.getNodeStatus(settingsStore.node.id))
const isUpgradeBlocked = computed(() => isAgentUpgradeBlocked(
  isAgent.value,
  data.value.upgrade_allowed,
  selectedNode.value,
))

type UpgradeChannel = typeof availableChannels[number]

function normalizeChannel(value: unknown): UpgradeChannel {
  if (typeof value === 'string' && availableChannels.includes(value as UpgradeChannel))
    return value as UpgradeChannel

  return 'stable'
}

const channel = ref<UpgradeChannel>('stable')

const channelOptions = computed<SelectProps['options']>(() => [
  {
    label: $gettext('Stable'),
    value: 'stable',
  },
  {
    label: $gettext('Pre-release'),
    value: 'prerelease',
  },
  {
    label: $gettext('Dev'),
    value: 'dev',
  },
])

const progressStrokeColor = {
  from: '#108ee9',
  to: '#87d068',
}

const modalVisible = ref(false)
const progressPercent = ref(0)
const progressStatus = ref('active') as Ref<'normal' | 'active' | 'success' | 'exception'>
const modalClosable = ref(false)
const getReleaseError = ref<string | false>(false)

const progressPercentComputed = computed(() => {
  return Number.parseFloat(progressPercent.value.toFixed(1))
})

function getLatestRelease() {
  loading.value = true
  getReleaseError.value = false
  data.value.body = ''
  upgrade.get_latest_release(channel.value).then(r => {
    data.value = r
    lastCheck.value = dayjs().format('YYYY-MM-DD HH:mm:ss')
  }).catch(e => {
    getReleaseError.value = e?.message || (isAgent.value
      ? $gettext('The controller release directory is not configured, or it has no agent build for this node.')
      : $gettext('Failed to fetch the latest release.'))
  }).finally(() => {
    loading.value = false
  })
}

const channelInitialized = ref(false)

watch(channel, () => {
  if (!channelInitialized.value)
    return

  getLatestRelease()
})

async function initUpgradeChannel() {
  try {
    const resp = await upgrade.get_channel()
    channel.value = normalizeChannel(resp?.channel)
  }
  finally {
    channelInitialized.value = true
    getLatestRelease()
  }
}

initUpgradeChannel()

const currentVersion = computed(() => isAgent.value
  ? data.value.cur_version?.version
  : version.version)

const currentVersionLabel = computed(() => {
  const value = currentVersion.value
  if (!value)
    return ''
  return value.startsWith('v')
    ? value
    : `v${value}`
})

const isLatestVer = computed(() => isSameReleaseVersion(currentVersion.value, data.value.name))

const runtimeShortSha = computed(() => {
  return data.value?.cur_version?.short_hash?.slice(0, 7) || ''
})

const releaseShortSha = computed(() => {
  if (!data.value?.name?.startsWith('sha-'))
    return ''

  return data.value.name.slice(4, 11)
})

const isCurrentDevBuild = computed(() => {
  if (channel.value !== 'dev')
    return false

  if (!runtimeShortSha.value || !releaseShortSha.value)
    return false

  return runtimeShortSha.value.toLowerCase() === releaseShortSha.value.toLowerCase()
})

const isCurrentChannelLatest = computed(() => {
  // Agent builds always carry a unique version (v<upstream>+agent.<timestamp>),
  // so there is no commit-hash comparison to make for the dev channel.
  if (isAgent.value)
    return isLatestVer.value

  if (channel.value === 'dev')
    return isCurrentDevBuild.value

  return isLatestVer.value
})

const logContainer = useTemplateRef('logContainer')

function log(msg: string) {
  const para = document.createElement('p')

  para.appendChild(document.createTextNode($gettext(msg)))

  logContainer.value!.appendChild(para)

  logContainer.value!.scroll({ top: 320, left: 0, behavior: 'smooth' })
}

const dryRun = computed(() => {
  return !!route.query.dry_run
})

const testCommitAndRestart = computed(() => {
  return !!route.query.test_commit_and_restart
})

async function performUpgrade() {
  if (upgrading.value)
    return

  // The button is disabled while the node is unpaired; keep the guard so a
  // stale view or a programmatic click still cannot start the upgrade.
  if (isUpgradeBlocked.value) {
    progressStatus.value = 'exception'
    progressPercent.value = 0
    modalVisible.value = true
    logContainer.value!.innerHTML = ''
    log($gettext('Complete the pairing before upgrading this agent.'))
    return
  }

  upgrading.value = true

  try {
    const secureSessionId = await upgrader.authorize()
    await upgrade.save_channel(channel.value).catch(() => null)

    progressStatus.value = 'active'
    modalClosable.value = false
    modalVisible.value = true
    progressPercent.value = 0
    logContainer.value!.innerHTML = ''
    log($gettext('Upgrading Nginx UI, please wait...'))
    // test_commit_and_restart is a debug switch of the full-instance upgrader;
    // a standalone agent ignores it, so report that instead of failing.
    if (isAgent.value && testCommitAndRestart.value)
      log($gettext('test_commit_and_restart is not supported by agent nodes and has been ignored.'))

    await upgrader.perform({
      secureSessionId,
      control: {
        dry_run: dryRun.value,
        channel: channel.value,
        test_commit_and_restart: isAgent.value ? false : testCommitAndRestart.value,
      },
      target: data.value.tag_name || data.value.name,
      onLog: log,
      onProgress: progress => { progressPercent.value = progress },
    })
    progressStatus.value = 'success'
    if (dryRun.value) {
      log($gettext('Dry run completed. No changes were made.'))
    }
    else {
      log($gettext('Upgraded successfully'))
      location.reload()
    }
  }
  catch (error) {
    if (error instanceof TwoFACancelledError || (error instanceof DOMException && error.name === 'AbortError'))
      return
    if (!modalVisible.value)
      throw error
    progressStatus.value = 'exception'
    const message = error instanceof Error
      ? error.message
      : String(error)
    log(message)
    // A failed agent upgrade has already handed control to the watchdog:
    // either it rolled back or the node is offline. Say so explicitly unless
    // the controller already did (it phrases health check and watchdog
    // failures itself).
    if (isAgent.value && !dryRun.value && !mentionsUpgradeRollback(message)) {
      log($gettext('The upgrade failed. The agent may have rolled back to the previous version, or the node may be offline; please check manually.'))
    }
  }
  finally {
    modalClosable.value = true
    upgrading.value = false
  }
}

const performUpgradeBtnText = computed(() => {
  // A standalone agent has no commit-hash dev build: its releases are versioned
  // from the controller manifest, so the local "Install" wording never applies.
  if (!isAgent.value && channel.value === 'dev' && !isCurrentDevBuild.value)
    return $gettext('Install')
  else if (isCurrentChannelLatest.value)
    return $gettext('Reinstall')
  else
    return $gettext('Upgrade')
})
</script>

<template>
  <ACard :title="$gettext('Upgrade')">
    <AModal
      v-model:open="modalVisible"
      :title="$gettext('Core Upgrade')"
      :mask-closable="false"
      :footer="null"
      :closable="modalClosable"
      force-render
    >
      <AProgress
        :stroke-color="progressStrokeColor"
        :percent="progressPercentComputed"
        :status="progressStatus"
      />

      <div
        ref="logContainer"
        class="core-upgrade-log-container"
      />
    </AModal>
    <div class="upgrade-container">
      <p>{{ $gettext('You can check Nginx UI upgrade at this page.') }}</p>
      <AAlert
        v-if="isAgent"
        type="info"
        :title="$gettext('Version source: the controller local release directory (offline).')"
        banner
      />
      <h3>
        {{ $gettext('Current Version') }}: {{ currentVersionLabel }}
        <span v-if="runtimeShortSha" class="short-hash">({{ runtimeShortSha }})</span>
      </h3>
      <template v-if="getReleaseError">
        <AAlert
          type="error"
          :title="getReleaseError"
          banner
        />
      </template>
      <template v-else>
        <p>{{ $gettext('OS') }}: {{ data.os }}</p>
        <p>{{ $gettext('Arch') }}: {{ data.arch }}</p>
        <p>{{ $gettext('Executable Path') }}: {{ data.ex_path }}</p>
        <p>
          {{ $gettext('Last checked at') }}: {{ lastCheck }}
          <AButton
            type="link"
            :loading="loading"
            :disabled="upgrading"
            @click="getLatestRelease"
          >
            {{ $gettext('Check again') }}
          </AButton>
        </p>
        <AFormItem :label="$gettext('Channel')">
          <ASelect
            v-model:value="channel"
            :options="channelOptions"
            :disabled="upgrading"
          />
        </AFormItem>
        <template v-if="!loading">
          <AAlert
            v-if="isUpgradeBlocked"
            type="warning"
            :title="$gettext('Complete the pairing before upgrading this agent.')"
            banner
          />
          <template v-else>
            <AAlert
              v-if="isCurrentChannelLatest"
              type="success"
              :title="$gettext('You are using the latest version')"
              banner
            />
            <AAlert
              v-else
              type="info"
              :title="$gettext('New version released')"
              banner
            />
          </template>
          <template v-if="dryRun">
            <br>
            <AAlert
              type="info"
              :title="$gettext('Dry run mode enabled')"
              banner
            />
          </template>
          <div class="control-btn">
            <ASpace>
              <AButton
                type="primary"
                ghost
                :loading="upgrading"
                :disabled="isUpgradeBlocked"
                @click="performUpgrade"
              >
                {{ performUpgradeBtnText }}
              </AButton>
            </ASpace>
          </div>
        </template>
      </template>
      <template v-if="data.body">
        <h2 class="latest-version">
          {{ data.name }}
          <ATag
            v-if="channel === 'stable'"
            color="green"
          >
            {{ $gettext('Stable') }}
          </ATag>
          <ATag
            v-if="channel === 'prerelease'"
            color="blue"
          >
            {{ $gettext('Pre-release') }}
          </ATag>
        </h2>

        <h3>{{ $gettext('Release Note') }}</h3>
        <div v-dompurify-html="marked.parse(data.body)" />

        <a
          v-if="data.html_url"
          :href="data.html_url"
          target="_blank"
        >
          {{ $gettext('View on GitHub') }}
        </a>
      </template>
    </div>
  </ACard>
</template>

<style lang="less">
.dark {
  .core-upgrade-log-container {
    background-color: rgba(0, 0, 0, 0.84);
  }
}

.core-upgrade-log-container {
  height: 320px;
  overflow: scroll;
  background-color: #f3f3f3;
  border-radius: 4px;
  margin-top: 15px;
  padding: 10px;

  p {
    font-size: 12px;
    line-height: 1.3;
  }
}
</style>

<style lang="less" scoped>
.upgrade-container {
  width: 100%;
  max-width: 600px;
  margin: 0 auto;
  padding: 0 10px;
}

.control-btn {
  margin: 15px 0;
}

.latest-version {
  display: flex;
  align-items: center;

  span.ant-tag {
    margin-left: 10px;
  }
}
</style>
