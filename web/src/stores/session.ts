import router from '@/router'
import { useAuthStore } from '@/stores/auth'

export interface ResettableStore {
  teardown: () => void
  reset: () => void
}

const featureStores = new Map<string, () => ResettableStore>()

export function registerFeatureStore(useStore: (() => ResettableStore) & { $id: string }): void {
  featureStores.set(useStore.$id, useStore)
}

/**
 * Aborts in-flight requests and clears cached data for every registered feature store.
 * Called on logout and unauthorized redirects so a different account never sees the previous session state.
 */
export function clearFeatureStores(): void {
  for (const useStore of featureStores.values()) {
    const store = useStore()
    store.teardown()
    store.reset()
  }
}

export async function redirectToLogin(): Promise<void> {
  useAuthStore().clearSession()

  if (router.currentRoute.value.path !== '/login') {
    await router.replace({
      path: '/login',
      query: { redirect: router.currentRoute.value.fullPath },
    })
  }
}
