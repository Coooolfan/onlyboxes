import { computed, ref } from 'vue'
import { defineStore } from 'pinia'

import { deleteAccountAPI, fetchAccountsAPI } from '@/services/auth.api'
import { redirectToLogin } from '@/stores/auth-redirect'
import { runConfirmedDelete, runGuardedLoad } from '@/stores/helpers'
import { registerFeatureStore } from '@/stores/session'
import { createRequestGuard } from '@/utils/async'
import type { AccountListItem } from '@/types/auth'

export const accountPageSize = 20

export const useAccountsStore = defineStore('accounts', () => {
  const loading = ref(false)
  const errorMessage = ref('')
  const accounts = ref<AccountListItem[]>([])
  const total = ref(0)
  const page = ref(1)
  const refreshedAt = ref<Date | null>(null)
  const deletingAccountID = ref('')

  const requests = createRequestGuard()
  const totalPages = computed(() => Math.max(1, Math.ceil(total.value / accountPageSize)))

  function reset(): void {
    loading.value = false
    errorMessage.value = ''
    accounts.value = []
    total.value = 0
    page.value = 1
    refreshedAt.value = null
    deletingAccountID.value = ''
  }

  const handleUnauthorized = () => redirectToLogin()

  async function loadAccounts(targetPage = page.value): Promise<void> {
    page.value = Math.max(1, Math.floor(targetPage))
    await runGuardedLoad(
      requests,
      loading,
      errorMessage,
      handleUnauthorized,
      'Failed to load accounts.',
      async (signal, isStale) => {
        const payload = await fetchAccountsAPI(page.value, accountPageSize, signal)
        if (isStale()) {
          return
        }
        accounts.value = payload.items ?? []
        total.value = payload.total ?? 0
        const serverPage = typeof payload.page === 'number' ? Math.floor(payload.page) : page.value
        page.value = Math.min(Math.max(1, serverPage), totalPages.value)
        refreshedAt.value = new Date()
      },
    )
  }

  function previousPage(): void {
    if (page.value > 1) {
      void loadAccounts(page.value - 1)
    }
  }

  function nextPage(): void {
    if (page.value < totalPages.value) {
      void loadAccounts(page.value + 1)
    }
  }

  async function deleteAccount(accountID: string): Promise<void> {
    const target = accounts.value.find((item) => item.account_id === accountID)
    await runConfirmedDelete(
      accountID,
      deletingAccountID,
      errorMessage,
      {
        title: 'Delete Account',
        message: 'The account and all of its console sessions are removed permanently.',
        detail: target ? `${target.username} (${accountID})` : accountID,
        confirmLabel: 'Delete Account',
        destructive: true,
      },
      handleUnauthorized,
      'Failed to delete account.',
      async () => {
        await deleteAccountAPI(accountID)
        const targetPage =
          accounts.value.length === 1 && page.value > 1 ? page.value - 1 : page.value
        await loadAccounts(targetPage)
      },
    )
  }

  function teardown(): void {
    requests.abort()
    loading.value = false
  }

  return {
    accountPageSize,
    loading,
    errorMessage,
    accounts,
    total,
    page,
    totalPages,
    refreshedAt,
    deletingAccountID,
    loadAccounts,
    previousPage,
    nextPage,
    deleteAccount,
    teardown,
    reset,
  }
})

registerFeatureStore(useAccountsStore)
