import type { Ref } from 'vue'

import { requestConfirm, type ConfirmRequest } from '@/composables/useConfirm'
import { isUnauthorizedError } from '@/services/http'
import { redirectToLogin } from '@/stores/auth-redirect'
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

export async function runNamedCreate<T>(
  name: string,
  creating: Ref<boolean>,
  errorMessage: Ref<string>,
  messages: { inProgress: string; fallback: string },
  task: (trimmedName: string) => Promise<T>,
): Promise<T> {
  if (creating.value) {
    throw new Error(messages.inProgress)
  }
  const trimmedName = name.trim()
  if (!trimmedName) {
    throw new Error('name is required')
  }

  creating.value = true
  errorMessage.value = ''
  try {
    return await task(trimmedName)
  } catch (error) {
    if (isUnauthorizedError(error)) {
      await redirectToLogin()
    }
    throw error instanceof Error ? error : new Error(messages.fallback)
  } finally {
    creating.value = false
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
  errorMessage.value = ''
  try {
    await action()
  } catch (error) {
    if (isUnauthorizedError(error)) {
      await redirectToLogin()
      return
    }
    errorMessage.value = toErrorMessage(error, fallbackError)
  } finally {
    if (deletingID.value === id) {
      deletingID.value = ''
    }
  }
}
