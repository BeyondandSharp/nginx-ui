import type { RouteLocationNormalizedLoadedGeneric } from 'vue-router'
import gettext from '@/gettext'
import { getAPIBase } from '@/lib/runtime'

export default async function loadTranslations(route: RouteLocationNormalizedLoadedGeneric) {
  if (gettext.current !== 'en') {
    await fetch(`${getAPIBase()}/translation/${gettext.current}`).then(async r => {
      gettext.translations[gettext.current] = await r.json()
    })

    if (route?.meta?.name)
      document.title = `${route.meta.name?.()} | Nginx UI`
  }

  watch(() => route, () => {
    if (route?.meta?.name)
      document.title = `${route.meta.name?.()} | Nginx UI`
  })
}
