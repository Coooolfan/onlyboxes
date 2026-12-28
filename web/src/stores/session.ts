import router from '@/router'
import { useAuthStore } from '@/stores/auth'

export {
  clearFeatureStores,
  registerFeatureStore,
  type ResettableStore,
} from '@/stores/featureStores'

export async function redirectToLogin(): Promise<void> {
  useAuthStore().clearSession()

  if (router.currentRoute.value.path !== '/login') {
    await router.replace({
      path: '/login',
      query: { redirect: router.currentRoute.value.fullPath },
    })
  }
}
