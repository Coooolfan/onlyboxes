import { ref } from 'vue'
import { defineStore } from 'pinia'

import { createAPIKeyAPI, deleteAPIKeyAPI, fetchAPIKeysAPI } from '@/services/workers.api'
import { runConfirmedDelete, runGuardedLoad, runNamedCreate } from '@/stores/helpers'
import { registerFeatureStore } from '@/stores/session'
import { createRequestGuard } from '@/utils/async'
import type { APIKeyCreateResponse, APIKeyItem } from '@/types/workers'

export const useAPIKeysStore = defineStore('apiKeys', () => {
  const loading = ref(false)
  const errorMessage = ref('')
  const apiKeys = ref<APIKeyItem[]>([])
  const creatingAPIKey = ref(false)
  const deletingAPIKeyID = ref('')

  const requests = createRequestGuard()

  function reset(): void {
    apiKeys.value = []
    loading.value = false
    errorMessage.value = ''
    creatingAPIKey.value = false
    deletingAPIKeyID.value = ''
  }

  async function loadAPIKeys(): Promise<void> {
    await runGuardedLoad(
      requests,
      loading,
      errorMessage,
      'Failed to load API keys.',
      async (signal, isStale) => {
        const payload = await fetchAPIKeysAPI(signal)
        if (!isStale()) {
          apiKeys.value = payload.items ?? []
        }
      },
    )
  }

  async function createAPIKey(name: string): Promise<APIKeyCreateResponse> {
    return runNamedCreate(
      name,
      creatingAPIKey,
      errorMessage,
      {
        inProgress: 'API key creation already in progress.',
        fallback: 'Failed to create API key.',
      },
      async (trimmedName) => {
        const created = await createAPIKeyAPI({ name: trimmedName })
        const keyValue = created.key.trim()
        if (!keyValue) {
          throw new Error('API returned empty api key value.')
        }
        await loadAPIKeys()
        return { ...created, key: keyValue }
      },
    )
  }

  async function deleteAPIKey(apiKeyID: string): Promise<void> {
    const target = apiKeys.value.find((item) => item.id === apiKeyID)
    await runConfirmedDelete(
      apiKeyID,
      deletingAPIKeyID,
      errorMessage,
      {
        title: 'Delete API Key',
        message: 'Automation using this key stops working immediately.',
        detail: target ? `${target.name} (${apiKeyID})` : apiKeyID,
        confirmLabel: 'Delete API Key',
        destructive: true,
      },
      'Failed to delete API key.',
      async () => {
        await deleteAPIKeyAPI(apiKeyID)
        await loadAPIKeys()
      },
    )
  }

  function teardown(): void {
    requests.abort()
    loading.value = false
  }

  return {
    apiKeys,
    loading,
    creatingAPIKey,
    deletingAPIKeyID,
    errorMessage,
    loadAPIKeys,
    createAPIKey,
    deleteAPIKey,
    teardown,
    reset,
  }
})

registerFeatureStore(useAPIKeysStore)
