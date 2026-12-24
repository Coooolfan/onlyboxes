import { defineStore } from 'pinia'

import { defaultConsoleRepoURL, defaultConsoleVersion } from '@/constants/console'
import { loginAPI, logoutAPI, probeSessionAPI } from '@/services/auth.api'
import { isUnauthorizedError } from '@/services/http'
import type { AccountProfile, AuthState, ConsoleSessionPayload } from '@/types/auth'

interface AuthStoreState {
  authState: AuthState
  bootstrapped: boolean
  bootstrapPromise: Promise<void> | null
  currentAccount: AccountProfile | null
  registrationEnabled: boolean
  consoleVersion: string
  consoleRepoURL: string
}

export const useAuthStore = defineStore('auth', {
  state: (): AuthStoreState => ({
    authState: 'loading',
    bootstrapped: false,
    bootstrapPromise: null,
    currentAccount: null,
    registrationEnabled: false,
    consoleVersion: defaultConsoleVersion,
    consoleRepoURL: defaultConsoleRepoURL,
  }),
  getters: {
    isAuthenticated: (state) => state.authState === 'authenticated',
    isAdmin: (state) => state.currentAccount?.is_admin === true,
    homePath(): string {
      return this.isAdmin ? '/workers' : '/tokens'
    },
  },
  actions: {
    applySession(payload: ConsoleSessionPayload): void {
      this.authState = 'authenticated'
      this.currentAccount = payload.account
      this.registrationEnabled = payload.registration_enabled
      this.consoleVersion = payload.console_version
      this.consoleRepoURL = payload.console_repo_url
      this.bootstrapped = true
    },

    clearSession(): void {
      this.currentAccount = null
      this.registrationEnabled = false
      this.consoleVersion = defaultConsoleVersion
      this.consoleRepoURL = defaultConsoleRepoURL
      this.authState = 'unauthenticated'
      this.bootstrapped = true
    },

    async bootstrap(): Promise<void> {
      if (this.bootstrapped) {
        return
      }
      if (this.bootstrapPromise) {
        await this.bootstrapPromise
        return
      }

      const task = (async () => {
        try {
          this.applySession(await probeSessionAPI())
        } catch (error) {
          this.clearSession()
          if (!isUnauthorizedError(error)) {
            throw error
          }
        } finally {
          this.bootstrapPromise = null
        }
      })()

      this.bootstrapPromise = task
      await task
    },

    async login(username: string, password: string): Promise<void> {
      try {
        this.applySession(await loginAPI(username, password))
      } catch (error) {
        throw error instanceof Error ? error : new Error('Failed to sign in.')
      }
    },

    async logout(): Promise<void> {
      try {
        await logoutAPI()
      } catch {
        // ignore network failures and force local logout state
      }
      this.clearSession()
    },
  },
})
