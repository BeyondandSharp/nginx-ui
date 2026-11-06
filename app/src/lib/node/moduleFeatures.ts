import modulesApi from '@/api/modules'

const features = ref<Record<string, boolean>>({})
let loaded = false

export async function refreshModuleFeatures() {
  loaded = false
  await loadModuleFeatures()
}

export async function loadModuleFeatures() {
  if (loaded)
    return
  try {
    const response = await modulesApi.features()
    features.value = response.features ?? {}
    loaded = true
  }
  catch {
    features.value = {}
  }
}

export function isModuleFeatureEnabled(feature: string): boolean {
  if (!feature)
    return true
  if (!(feature in features.value))
    return true
  return features.value[feature]
}
