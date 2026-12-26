import {
  createTrustedTokenAPI,
  deleteTrustedTokenAPI,
  fetchTrustedTokensAPI,
} from '@/services/workers.api'
import { defineCredentialStore } from '@/stores/helpers'

export const useTokensStore = defineCredentialStore({
  id: 'tokens',
  fetchList: fetchTrustedTokensAPI,
  createItem: createTrustedTokenAPI,
  deleteItem: deleteTrustedTokenAPI,
  messages: {
    loadFailed: 'Failed to load trusted tokens.',
    createInProgress: 'Trusted token creation already in progress.',
    createFailed: 'Failed to create trusted token.',
    deleteFailed: 'Failed to delete trusted token.',
  },
  confirmDelete: {
    title: 'Delete Trusted Token',
    message: 'Clients still using this token lose MCP access immediately.',
    confirmLabel: 'Delete Token',
  },
})
