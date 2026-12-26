import { ref, type Ref } from 'vue'
import { defineStore } from 'pinia'

import { requestConfirm, type ConfirmRequest } from '@/composables/useConfirm'
import { isUnauthorizedError } from '@/services/http'
import { redirectToLogin, registerFeatureStore } from '@/stores/session'
import { createRequestGuard, isAbortError, toErrorMessage } from '@/utils/async'

export async function runGuardedLoad(
  guard: ReturnType<typeof createRequestGuard>,
  loading: Ref<boolean>,
  errorMessage: Ref<string>,
  fallbackError: string,
  task: (signal: AbortSignal, isStale: () => boolean) => Promise<void>,
): Promise<void> {
  const token = guard.begin()
  loading.value = true
  errorMessage.value = ''

  try {
    await task(token.signal, token.isStale)
  } catch (error) {
    if (isAbortError(error) || token.isStale()) {
      return
    }
    if (isUnauthorizedError(error)) {
      await redirectToLogin()
      return
    }
    errorMessage.value = toErrorMessage(error, fallbackError)
  } finally {
    if (token.release()) {
      loading.value = false
    }
  }
}

export async function runStoreAction<T>(
  errorMessage: Ref<string>,
  fallbackError: string,
  action: () => Promise<T>,
): Promise<T | null> {
  errorMessage.value = ''
  try {
    return await action()
  } catch (error) {
    if (isUnauthorizedError(error)) {
      await redirectToLogin()
      return null
    }
    errorMessage.value = toErrorMessage(error, fallbackError)
    return null
  }
}

export async function runConfirmedDelete(
  id: string,
  deletingID: Ref<string>,
  errorMessage: Ref<string>,
  confirm: ConfirmRequest,
  fallbackError: string,
  action: () => Promise<void>,
): Promise<void> {
  if (!id || deletingID.value === id) {
    return
  }
  if (!(await requestConfirm(confirm))) {
    return
  }

  deletingID.value = id
  try {
    await runStoreAction(errorMessage, fallbackError, action)
  } finally {
    if (deletingID.value === id) {
      deletingID.value = ''
    }
  }
}

export interface CredentialStoreOptions<TItem extends { id: string; name: string }, TCreated> {
  id: string
  fetchList: (signal: AbortSignal) => Promise<{ items: TItem[] }>
  createItem: (input: { name: string }) => Promise<TCreated>
  deleteItem: (id: string) => Promise<void>
  messages: {
    loadFailed: string
    createInProgress: string
    createFailed: string
    deleteFailed: string
  }
  confirmDelete: {
    title: string
    message: string
    confirmLabel: string
  }
}

export function defineCredentialStore<TItem extends { id: string; name: string }, TCreated>(
  options: CredentialStoreOptions<TItem, TCreated>,
) {
  const useStore = defineStore(options.id, () => {
    const loading = ref(false)
    const errorMessage = ref('')
    const items = ref<TItem[]>([]) as Ref<TItem[]>
    const refreshedAt = ref<Date | null>(null)
    const creating = ref(false)
    const deletingID = ref('')

    const requests = createRequestGuard()

    function reset(): void {
      items.value = []
      loading.value = false
      errorMessage.value = ''
      refreshedAt.value = null
      creating.value = false
      deletingID.value = ''
    }

    async function load(): Promise<void> {
      await runGuardedLoad(
        requests,
        loading,
        errorMessage,
        options.messages.loadFailed,
        async (signal, isStale) => {
          const payload = await options.fetchList(signal)
          if (!isStale()) {
            items.value = payload.items
            refreshedAt.value = new Date()
          }
        },
      )
    }

    async function create(name: string): Promise<TCreated> {
      if (creating.value) {
        throw new Error(options.messages.createInProgress)
      }
      const trimmedName = name.trim()
      if (!trimmedName) {
        throw new Error('name is required')
      }

      creating.value = true
      errorMessage.value = ''
      try {
        const created = await options.createItem({ name: trimmedName })
        await load()
        return created
      } catch (error) {
        if (isUnauthorizedError(error)) {
          await redirectToLogin()
        }
        throw error instanceof Error ? error : new Error(options.messages.createFailed)
      } finally {
        creating.value = false
      }
    }

    async function remove(id: string): Promise<void> {
      const target = items.value.find((item) => item.id === id)
      await runConfirmedDelete(
        id,
        deletingID,
        errorMessage,
        {
          title: options.confirmDelete.title,
          message: options.confirmDelete.message,
          detail: target ? `${target.name} (${id})` : id,
          confirmLabel: options.confirmDelete.confirmLabel,
          destructive: true,
        },
        options.messages.deleteFailed,
        async () => {
          await options.deleteItem(id)
          await load()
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
      items,
      refreshedAt,
      creating,
      deletingID,
      load,
      create,
      remove,
      teardown,
      reset,
    }
  })

  registerFeatureStore(useStore)
  return useStore
}
