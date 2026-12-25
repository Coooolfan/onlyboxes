import { ref } from 'vue'
import { defineStore } from 'pinia'

import {
  createTrustedTokenAPI,
  deleteTrustedTokenAPI,
  fetchTrustedTokensAPI,
} from '@/services/workers.api'
import { runConfirmedDelete, runGuardedLoad, runNamedCreate } from '@/stores/helpers'
import { registerFeatureStore } from '@/stores/session'
import { createRequestGuard } from '@/utils/async'
import type { TrustedTokenCreateResponse, TrustedTokenItem } from '@/types/workers'

export const useTokensStore = defineStore('tokens', () => {
  const loading = ref(false)
  const errorMessage = ref('')
  const trustedTokens = ref<TrustedTokenItem[]>([])
  const refreshedAt = ref<Date | null>(null)
  const creatingTrustedToken = ref(false)
  const deletingTrustedTokenID = ref('')

  const requests = createRequestGuard()

  function reset(): void {
    trustedTokens.value = []
    loading.value = false
    errorMessage.value = ''
    refreshedAt.value = null
    deletingTrustedTokenID.value = ''
    creatingTrustedToken.value = false
  }

  async function loadTokens(): Promise<void> {
    await runGuardedLoad(
      requests,
      loading,
      errorMessage,
      'Failed to load trusted tokens.',
      async (signal, isStale) => {
        const payload = await fetchTrustedTokensAPI(signal)
        if (!isStale()) {
          trustedTokens.value = payload.items ?? []
          refreshedAt.value = new Date()
        }
      },
    )
  }

  async function createTrustedToken(name: string): Promise<TrustedTokenCreateResponse> {
    return runNamedCreate(
      name,
      creatingTrustedToken,
      errorMessage,
      {
        inProgress: 'Trusted token creation already in progress.',
        fallback: 'Failed to create trusted token.',
      },
      async (trimmedName) => {
        const created = await createTrustedTokenAPI({ name: trimmedName })
        const tokenValue = created.token.trim()
        if (!tokenValue) {
          throw new Error('API returned empty token value.')
        }
        await loadTokens()
        return { ...created, token: tokenValue }
      },
    )
  }

  async function deleteTrustedToken(tokenID: string): Promise<void> {
    const target = trustedTokens.value.find((item) => item.id === tokenID)
    await runConfirmedDelete(
      tokenID,
      deletingTrustedTokenID,
      errorMessage,
      {
        title: 'Delete Trusted Token',
        message: 'Clients still using this token lose MCP access immediately.',
        detail: target ? `${target.name} (${tokenID})` : tokenID,
        confirmLabel: 'Delete Token',
        destructive: true,
      },
      'Failed to delete trusted token.',
      async () => {
        await deleteTrustedTokenAPI(tokenID)
        await loadTokens()
      },
    )
  }

  function teardown(): void {
    requests.abort()
    loading.value = false
  }

  return {
    loading,
    errorMessage,
    trustedTokens,
    refreshedAt,
    creatingTrustedToken,
    deletingTrustedTokenID,
    loadTokens,
    createTrustedToken,
    deleteTrustedToken,
    teardown,
    reset,
  }
})

registerFeatureStore(useTokensStore)
