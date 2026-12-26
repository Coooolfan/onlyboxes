<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'

import CreateAccountModal from '@/components/accounts/CreateAccountModal.vue'
import PageHeader from '@/components/layout/PageHeader.vue'
import AppAlert from '@/components/ui/AppAlert.vue'
import AppBadge from '@/components/ui/AppBadge.vue'
import AppButton from '@/components/ui/AppButton.vue'
import AppPagination from '@/components/ui/AppPagination.vue'
import { accountPageSize, useAccountsStore } from '@/stores/accounts'
import { useAuthStore } from '@/stores/auth'
import { formatDateTime } from '@/utils/datetime'

const authStore = useAuthStore()
const accountsStore = useAccountsStore()

const showCreateAccountModal = ref(false)

const currentAccountId = computed(() => authStore.currentAccount?.account_id ?? '')
const canCreateAccount = computed(() => authStore.isAdmin && authStore.registrationEnabled)

async function refresh(): Promise<void> {
  await accountsStore.loadAccounts(accountsStore.page)
}

onMounted(refresh)
onBeforeUnmount(() => {
  accountsStore.teardown()
})
</script>

<template>
  <div class="grid gap-6">
    <PageHeader
      eyebrow="Onlyboxes / Account Console"
      title="Account Administration"
      :loading="accountsStore.loading"
      :refreshed-at="accountsStore.refreshedAt"
      @refresh="refresh"
    >
      <template #subtitle>
        Account: <strong>{{ authStore.currentAccount?.username ?? '--' }}</strong>
      </template>
      <template #actions>
        <AppButton v-if="canCreateAccount" icon="plus" @click="showCreateAccountModal = true">
          Create Account
        </AppButton>
      </template>
    </PageHeader>

    <AppAlert v-if="accountsStore.errorMessage" tone="error" with-icon>
      {{ accountsStore.errorMessage }}
    </AppAlert>

    <section
      v-if="authStore.isAdmin"
      class="account-panel ui-rise overflow-hidden rounded-lg border border-stroke bg-surface shadow-card max-[620px]:rounded-default"
    >
      <header class="border-b border-stroke bg-surface-soft px-6 py-5">
        <h2 class="m-0 text-lg font-semibold">Accounts</h2>
        <p class="m-0 mt-1 text-sm text-secondary">{{ accountsStore.total }} accounts in total</p>
      </header>

      <div class="overflow-x-auto">
        <table class="w-full min-w-[720px] border-collapse">
          <thead>
            <tr>
              <th scope="col" class="ui-th">Username</th>
              <th scope="col" class="ui-th">Role</th>
              <th scope="col" class="ui-th">Created</th>
              <th scope="col" class="ui-th">Updated</th>
              <th scope="col" class="ui-th text-right">Actions</th>
            </tr>
          </thead>
          <tbody>
            <tr v-if="accountsStore.accounts.length === 0">
              <td colspan="5" class="ui-td text-center text-secondary">
                <span class="block py-8">No accounts found on this page.</span>
              </td>
            </tr>

            <tr
              v-for="item in accountsStore.accounts"
              :key="item.account_id"
              class="transition-colors duration-200 hover:bg-surface-soft"
            >
              <td class="ui-td">
                <div class="flex items-center gap-2">
                  <span class="font-medium">{{ item.username }}</span>
                  <AppBadge v-if="item.account_id === currentAccountId" pill>Current</AppBadge>
                </div>
                <p class="m-0 mt-1 font-mono text-xs text-secondary">{{ item.account_id }}</p>
              </td>
              <td class="ui-td">
                <AppBadge :tone="item.is_admin ? 'admin' : 'member'" pill>
                  {{ item.is_admin ? 'Admin' : 'Member' }}
                </AppBadge>
              </td>
              <td class="ui-td text-secondary">{{ formatDateTime(item.created_at) }}</td>
              <td class="ui-td text-secondary">{{ formatDateTime(item.updated_at) }}</td>
              <td class="ui-td text-right">
                <AppButton
                  v-if="!item.is_admin && item.account_id !== currentAccountId"
                  class="account-delete-btn"
                  variant="danger"
                  size="sm"
                  icon="trash"
                  :loading="accountsStore.deletingAccountID === item.account_id"
                  @click="accountsStore.deleteAccount(item.account_id)"
                >
                  {{
                    accountsStore.deletingAccountID === item.account_id ? 'Deleting...' : 'Delete'
                  }}
                </AppButton>
                <span v-else class="text-xs text-secondary">Protected</span>
              </td>
            </tr>
          </tbody>
        </table>
      </div>

      <div class="border-t border-stroke bg-surface-soft">
        <AppPagination
          :page="accountsStore.page"
          :total-pages="accountsStore.totalPages"
          :total="accountsStore.total"
          :page-size="accountPageSize"
          :loading="accountsStore.loading"
          item-label="accounts"
          @prev="accountsStore.previousPage"
          @next="accountsStore.nextPage"
        />
      </div>
    </section>

    <CreateAccountModal
      v-if="showCreateAccountModal"
      @close="showCreateAccountModal = false"
      @created="refresh"
    />
  </div>
</template>
