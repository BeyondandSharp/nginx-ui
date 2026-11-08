import type { StorageChangeEvent } from '@/api/modules'
import { onBeforeUnmount, onMounted } from 'vue'
import { useWebSocketEventBusStore } from '@/pinia'

/**
 * Subscribe to committed storage writes for any collection.
 *
 * The host publishes `<owner>/<name>.changed` events (payload schema
 * `store.v1`) after a provider commits a write. Events are refresh hints, not
 * transactions: consumers should re-read the data instead of trusting the id.
 */
export function useStorageEvents(
  onChange: (event: StorageChangeEvent) => void,
  shouldHandle?: (event: StorageChangeEvent) => boolean,
) {
  const eventBus = useWebSocketEventBusStore()
  let subscriptionId = ''

  onMounted(() => {
    subscriptionId = eventBus.subscribe<StorageChangeEvent>('*.changed', event => {
      if (shouldHandle && !shouldHandle(event))
        return
      onChange(event)
    })
  })

  onBeforeUnmount(() => {
    if (subscriptionId)
      eventBus.unsubscribe(subscriptionId)
  })
}
