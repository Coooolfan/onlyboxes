import router from '@/router'
import { useAuthStore } from '@/stores/auth'
import { clearFeatureStores } from '@/stores/session'

export async function redirectToLogin(resetState?: () => void): Promise<void> {
  const authStore = useAuthStore()
  authStore.clearSession()
  clearFeatureStores()
  resetState?.()

  if (router.currentRoute.value.path !== '/login') {
    await router.replace({
      path: '/login',
      query: { redirect: router.currentRoute.value.fullPath },
    })
  }
}
