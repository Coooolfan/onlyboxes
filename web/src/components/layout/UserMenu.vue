<script setup lang="ts">
import { computed, ref, useId } from 'vue'

import AppIcon from '@/components/ui/AppIcon.vue'
import { useAuthStore } from '@/stores/auth'

const emit = defineEmits<{
  changePassword: []
  apiKeys: []
  logout: []
}>()

const authStore = useAuthStore()

const menuRef = ref<HTMLElement | null>(null)
const menuId = useId()
const open = ref(false)

const username = computed(() => authStore.currentAccount?.username ?? '')
const initial = computed(() => username.value.charAt(0).toUpperCase() || 'U')
const roleLabel = computed(() => (authStore.isAdmin ? 'Administrator' : 'User'))

function handleToggle(event: ToggleEvent): void {
  open.value = event.newState === 'open'
}

function closeMenu(): void {
  menuRef.value?.hidePopover()
}
</script>

<template>
  <div class="relative">
    <button
      type="button"
      class="user-menu-trigger ui-focusable flex items-center gap-2 rounded-full p-1.5 transition-colors hover:bg-surface-soft"
      aria-haspopup="menu"
      :aria-expanded="open"
      :aria-controls="menuId"
      :popovertarget="menuId"
      :aria-label="`Account menu for ${username}`"
    >
      <span
        class="flex h-8 w-8 items-center justify-center rounded-full bg-accent text-sm font-bold text-accent-contrast"
        aria-hidden="true"
      >
        {{ initial }}
      </span>
    </button>

    <div
      :id="menuId"
      ref="menuRef"
      popover="auto"
      class="user-menu-popover w-56 rounded-md border border-stroke bg-surface py-1 text-primary shadow-modal"
      role="menu"
      @toggle="handleToggle"
    >
      <div class="border-b border-stroke/50 px-4 py-2">
        <p class="m-0 truncate text-sm font-medium text-primary">{{ username }}</p>
        <p class="m-0 truncate text-xs text-secondary">{{ roleLabel }}</p>
      </div>

      <button
        type="button"
        role="menuitem"
        class="flex w-full items-center gap-2 px-4 py-2 text-left text-sm whitespace-nowrap text-primary transition-colors hover:bg-surface-soft"
        @click="(closeMenu(), emit('changePassword'))"
      >
        <AppIcon name="lock" :size="14" />
        Change Password
      </button>
      <button
        type="button"
        role="menuitem"
        class="flex w-full items-center gap-2 px-4 py-2 text-left text-sm whitespace-nowrap text-primary transition-colors hover:bg-surface-soft"
        @click="(closeMenu(), emit('apiKeys'))"
      >
        <AppIcon name="key" :size="14" />
        API Keys
      </button>
      <button
        type="button"
        role="menuitem"
        class="flex w-full items-center gap-2 px-4 py-2 text-left text-sm whitespace-nowrap text-offline transition-colors hover:bg-offline/10"
        @click="(closeMenu(), emit('logout'))"
      >
        <AppIcon name="logout" :size="14" />
        Logout
      </button>
    </div>
  </div>
</template>
