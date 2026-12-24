import type { Ref } from 'vue'

import { requestConfirm, type ConfirmRequest } from '@/composables/useConfirm'
import { isUnauthorizedError } from '@/services/http'
import { createRequestGuard, isAbortError, toErrorMessage } from '@/utils/async'

export async function runGuardedLoad(
  guard: ReturnType<typeof createRequestGuard>,
  loading: Ref<boolean>,
  errorMessage: Ref<string>,
  onUnauthorized: () => Promise<void>,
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
      await onUnauthorized()
      return
    }
    errorMessage.value = toErrorMessage(error, fallbackError)
  } finally {
    if (token.release()) {
      loading.value = false
    }
  }
}

export async function runConfirmedDelete(
  id: string,
  deletingID: Ref<string>,
  errorMessage: Ref<string>,
  confirm: ConfirmRequest,
  onUnauthorized: () => Promise<void>,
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
      await onUnauthorized()
      return
    }
    errorMessage.value = toErrorMessage(error, fallbackError)
  } finally {
    if (deletingID.value === id) {
      deletingID.value = ''
    }
  }
}
