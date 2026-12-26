import { createAPIKeyAPI, deleteAPIKeyAPI, fetchAPIKeysAPI } from '@/services/workers.api'
import { defineCredentialStore } from '@/stores/helpers'

export const useAPIKeysStore = defineCredentialStore({
  id: 'apiKeys',
  fetchList: fetchAPIKeysAPI,
  createItem: createAPIKeyAPI,
  deleteItem: deleteAPIKeyAPI,
  messages: {
    loadFailed: 'Failed to load API keys.',
    createInProgress: 'API key creation already in progress.',
    createFailed: 'Failed to create API key.',
    deleteFailed: 'Failed to delete API key.',
  },
  confirmDelete: {
    title: 'Delete API Key',
    message: 'Automation using this key stops working immediately.',
    confirmLabel: 'Delete API Key',
  },
})
