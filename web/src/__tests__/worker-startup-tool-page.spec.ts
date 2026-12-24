import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import router from '../router'
import { setPrefill } from '../composables/useWorkerStartupPrefill'
import { jsonResponse, memberSessionPayload, mountApp, settleUI, stubFetch } from './testkit'

const mountTool = () => mountApp('/tools/worker-startup', { skipLoginBounce: true })
const stubMemberSession = () =>
  stubFetch((url) =>
    url === '/api/v1/auth/session' ? jsonResponse(memberSessionPayload) : undefined,
  )

describe('Worker Startup Tool Page', () => {
  beforeEach(() => vi.restoreAllMocks())
  afterEach(() => vi.unstubAllGlobals())

  it('allows non-admin users to access the route without loading workers/accounts/tokens APIs', async () => {
    const fetchMock = stubMemberSession()
    const wrapper = await mountTool()

    expect(router.currentRoute.value.path).toBe('/tools/worker-startup')
    expect(wrapper.text()).toContain('Worker Startup Tool')
    expect(wrapper.get('[data-testid="copy-startup-command"]').attributes('disabled')).toBeDefined()

    const requestedURLs = fetchMock.mock.calls.map(([input]) => String(input))
    expect(requestedURLs.some((url) => url.startsWith('/api/v1/workers'))).toBe(false)
    expect(requestedURLs.some((url) => url.startsWith('/api/v1/accounts'))).toBe(false)
    expect(requestedURLs.some((url) => url.startsWith('/api/v1/tokens'))).toBe(false)
    wrapper.unmount()
  })

  it('updates command preview after switching worker type', async () => {
    stubMemberSession()
    const wrapper = await mountTool()

    expect(wrapper.get('[data-testid="startup-command-preview"]').text()).toContain(
      './onlyboxes-worker-docker',
    )
    await wrapper.get('[data-testid="worker-kind-sys-btn"]').trigger('click')
    await settleUI()
    expect(wrapper.get('[data-testid="startup-command-preview"]').text()).toContain(
      './onlyboxes-worker-sys',
    )
    wrapper.unmount()
  })

  it('updates command preview after switching to worker-boxlite', async () => {
    stubMemberSession()
    const wrapper = await mountTool()

    await wrapper.get('[data-testid="worker-kind-boxlite-btn"]').trigger('click')
    await settleUI()

    const previewText = wrapper.get('[data-testid="startup-command-preview"]').text()
    expect(previewText).toContain('./onlyboxes-worker-boxlite')
    expect(previewText).toContain('WORKER_PYTHON_EXEC_BOXLITE_IMAGE')
    wrapper.unmount()
  })

  it('renders and downloads config.toml from the preview panel', async () => {
    stubMemberSession()
    const wrapper = await mountTool()

    await wrapper.get('[data-testid="preview-mode-config-file-btn"]').trigger('click')
    await settleUI()

    const previewText = wrapper.get('[data-testid="config-file-preview"]').text()
    expect(previewText).toContain('console_grpc_target = "127.0.0.1:50051"')
    expect(previewText).toContain('heartbeat_interval_sec = 5')
    expect(wrapper.get('[data-testid="download-config-file"]').attributes('disabled')).toBeDefined()

    await wrapper.get('[data-testid="worker-id-input"]').setValue('node-docker-1')
    await wrapper.get('[data-testid="worker-secret-input"]').setValue('secret-docker-1')
    await settleUI()
    expect(
      wrapper.get('[data-testid="download-config-file"]').attributes('disabled'),
    ).toBeUndefined()

    const createObjectURL = vi.fn(() => 'blob:config-toml')
    const revokeObjectURL = vi.fn()
    vi.stubGlobal('URL', { ...URL, createObjectURL, revokeObjectURL })
    const clickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => undefined)

    await wrapper.get('[data-testid="download-config-file"]').trigger('click')
    expect(createObjectURL).toHaveBeenCalledTimes(1)
    expect(clickSpy).toHaveBeenCalledTimes(1)
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:config-toml')

    clickSpy.mockRestore()
    wrapper.unmount()
  })

  it('shows prefilled credential hints and blocks route leave when opened from goToStartupTool', async () => {
    stubMemberSession()
    const confirmMock = vi.fn(() => false)
    vi.stubGlobal('confirm', confirmMock)

    setPrefill({
      workerKind: 'worker-docker',
      workerID: 'node-2',
      workerSecret: 'secret-2',
      consoleGRPCTarget: '127.0.0.1:50051',
    })

    const wrapper = await mountTool()
    expect(wrapper.get('[data-testid="prefilled-credentials-notice"]').text()).toContain(
      'WORKER_ID and WORKER_SECRET are already filled in',
    )
    expect(wrapper.get('[data-testid="worker-id-prefilled-hint"]').text()).toContain(
      'Already Filled',
    )
    expect(wrapper.get('[data-testid="worker-secret-prefilled-hint"]').text()).toContain(
      'Already Filled',
    )

    await router.push('/tokens')
    await settleUI()

    expect(confirmMock).toHaveBeenCalledWith(
      'WORKER_ID and WORKER_SECRET are already filled in. This is the last time the key will be visible. Please confirm you have saved them before leaving this page.',
    )
    expect(router.currentRoute.value.path).toBe('/tools/worker-startup')
    wrapper.unmount()
  })

  it('applies Temporary Probe preset without clearing prefilled credentials', async () => {
    stubMemberSession()
    setPrefill({
      workerKind: 'worker-sys',
      workerID: 'prefilled-id',
      workerSecret: 'prefilled-secret',
      consoleGRPCTarget: 'old.example.test:50051',
    })

    const wrapper = await mountTool()
    const temporaryProbeButton = wrapper
      .findAll('button')
      .find((n) => n.text().trim() === 'Temporary Probe')
    expect(temporaryProbeButton).toBeTruthy()
    await temporaryProbeButton!.trigger('click')
    await settleUI()

    const expectedGRPCTarget = `${window.location.hostname}:50051`
    const previewText = wrapper.get('[data-testid="startup-command-preview"]').text()
    expect(previewText).toContain('/static/worker-startup.sh')
    expect(previewText).toContain("bash -s -- --node-id 'prefilled-id'")
    expect(previewText).toContain("--worker-secret 'prefilled-secret'")
    expect(previewText).toContain(`--grpc-target '${expectedGRPCTarget}'`)
    expect(previewText).toContain('--console-insecure true')
    expect(previewText).not.toContain('WORKER_NODE_NAME=')
    expect(previewText).not.toContain('WORKER_CONSOLE_INSECURE=')
    expect(previewText).not.toContain('WORKER_COMPUTER_USE_COMMAND_WHITELIST_MODE=')
    expect(previewText).not.toContain('WORKER_READ_IMAGE_ALLOWED_PATHS=')

    expect(wrapper.find('[data-testid="sys-advanced-section"]').exists()).toBe(false)
    const labelTexts = wrapper.findAll('label').map((node) => node.text())
    expect(labelTexts.some((text) => text.includes('WORKER_NODE_NAME'))).toBe(false)
    expect(labelTexts.some((text) => text.includes('Worker Binary Path'))).toBe(false)
    expect(labelTexts.some((text) => text.includes('WORKER_CONSOLE_INSECURE'))).toBe(true)
    wrapper.unmount()
  })

  it('reflects advanced sys inputs into command preview', async () => {
    stubMemberSession()
    const wrapper = await mountTool()

    await wrapper.get('[data-testid="worker-kind-sys-btn"]').trigger('click')
    await settleUI()
    ;(wrapper.get('[data-testid="sys-advanced-section"]').element as HTMLDetailsElement).open = true
    await settleUI()

    await wrapper.get('[data-testid="sys-whitelist-textarea"]').setValue('echo\ntime')
    await wrapper.get('[data-testid="sys-paths-textarea"]').setValue('/tmp/a.png')
    await settleUI()

    const previewText = wrapper.get('[data-testid="startup-command-preview"]').text()
    expect(previewText).toContain('WORKER_COMPUTER_USE_COMMAND_WHITELIST=\'["echo","time"]\' \\')
    expect(previewText).toContain('WORKER_READ_IMAGE_ALLOWED_PATHS=\'["/tmp/a.png"]\' \\')
    wrapper.unmount()
  })

  it('disables whitelist textarea in allow_all mode', async () => {
    stubMemberSession()
    const wrapper = await mountTool()

    await wrapper.get('[data-testid="worker-kind-sys-btn"]').trigger('click')
    await settleUI()
    ;(wrapper.get('[data-testid="sys-advanced-section"]').element as HTMLDetailsElement).open = true
    await settleUI()

    expect(
      wrapper.get('[data-testid="sys-whitelist-textarea"]').attributes('disabled'),
    ).toBeUndefined()
    const allowAllButton = wrapper
      .findAll('button')
      .find((node) => node.text().trim() === 'allow_all')
    expect(allowAllButton).toBeTruthy()
    await allowAllButton!.trigger('click')
    await settleUI()

    expect(
      wrapper.get('[data-testid="sys-whitelist-textarea"]').attributes('disabled'),
    ).toBeDefined()
    expect(wrapper.text()).toContain('Disabled because allow_all mode ignores whitelist entries.')
    wrapper.unmount()
  })
})
