<script setup lang="ts">
import type { RuntimeModule } from '@/api/modules'
import { message } from 'antdv-next'
import modulesApi from '@/api/modules'
import { bytesToSize } from '@/lib/helper'
import { refreshModuleFeatures } from '@/lib/node/moduleFeatures'

const modules = ref<RuntimeModule[]>([])
const loading = ref(true)
const toggling = ref<Record<string, boolean>>({})

async function load() {
  loading.value = true
  try {
    const response = await modulesApi.list()
    modules.value = response.modules ?? []
  }
  finally {
    loading.value = false
  }
}

async function toggle(module: RuntimeModule, enabled: boolean) {
  toggling.value[module.name] = true
  try {
    const updated = enabled
      ? await modulesApi.enable(module.name)
      : await modulesApi.disable(module.name)
    const index = modules.value.findIndex(item => item.name === module.name)
    if (index >= 0) {
      modules.value[index] = {
        ...modules.value[index],
        ...updated,
      }
    }
    await refreshModuleFeatures()
    message.success(enabled
      ? $gettext('Module enabled')
      : $gettext('Module disabled'))
  }
  finally {
    toggling.value[module.name] = false
  }
}

onMounted(load)
</script>

<template>
  <div class="p-6">
    <ACard :title="$gettext('Module Management')" variant="borderless">
      <ASpin :spinning="loading">
        <div class="flex flex-col gap-4">
          <ACard v-for="module in modules" :key="module.name" size="small" variant="outlined">
            <div class="flex flex-wrap items-center justify-between gap-4">
              <div class="min-w-0">
                <div class="flex items-center gap-2">
                  <span class="text-base font-medium">{{ module.name }}</span>
                  <ATag :color="module.active ? 'green' : module.enabled ? 'orange' : 'default'">
                    {{ module.active ? $gettext('Active') : module.enabled ? $gettext('Inactive') : $gettext('Disabled') }}
                  </ATag>
                  <ATag color="blue">
                    v{{ module.version }}
                  </ATag>
                  <ATag>{{ bytesToSize(module.size) }}</ATag>
                  <ATag v-if="module.kind">
                    {{ module.kind }}
                  </ATag>
                  <ATag v-if="module.runtime">
                    {{ module.runtime }}
                  </ATag>
                </div>
                <div class="mt-1 text-sm op-60">
                  {{ module.description }}
                </div>
                <div v-if="module.error" class="mt-1 text-xs text-red-500">
                  {{ module.error }}
                </div>
              </div>
              <ASwitch
                :checked="module.enabled"
                :loading="toggling[module.name]"
                @change="value => toggle(module, Boolean(value))"
              />
            </div>
          </ACard>
        </div>
      </ASpin>
    </ACard>
  </div>
</template>
