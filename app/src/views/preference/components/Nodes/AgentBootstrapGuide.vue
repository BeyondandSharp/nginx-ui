<script setup lang="ts">
import { SettingPanel } from '@/components/SettingPanel'
import CodeBlock from '../NginxHostSetup/CodeBlock.vue'
</script>

<template>
  <SettingPanel
    class="mt-4"
    :title="$gettext('Connect an Agent')"
    :description="$gettext('Run the lightweight Nginx UI agent on a remote host, then add that host as a node above.')"
  >
    <div class="agent-bootstrap-guide">
      <p class="agent-bootstrap-guide__step">
        {{ $gettext('Start the agent on the remote host:') }}
      </p>
      <CodeBlock
        code="nginx-ui agent"
        :title="$gettext('Start the agent')"
      />

      <p class="agent-bootstrap-guide__step">
        {{ $gettext('Read the Node Secret generated on the agent host:') }}
      </p>
      <CodeBlock
        code="nginx-ui agent info --secret"
        :title="$gettext('Read the Node Secret')"
      />

      <AAlert
        class="mt-3"
        type="info"
        show-icon
        :title="$gettext('The node URL is the HTTP or HTTPS address the agent listens on. The Node Secret is generated on the agent host, so copy it from the command output above.')"
      />
    </div>
  </SettingPanel>
</template>

<style lang="less" scoped>
.agent-bootstrap-guide {
  padding-bottom: 12px;
}

.agent-bootstrap-guide__step {
  margin: 12px 0 8px;
  font-size: 13px;
  line-height: 1.5;
  color: var(--ant-color-text-secondary);

  &:first-child {
    margin-top: 0;
  }
}
</style>
