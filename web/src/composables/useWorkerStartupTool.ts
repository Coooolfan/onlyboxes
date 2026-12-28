import { computed, reactive, ref, watch, type ComputedRef } from 'vue'

import type {
  StartupCommandBuildResult,
  WorkerBoxliteStartupConfig,
  WorkerCallTimeoutMode,
  WorkerDockerStartupConfig,
  WorkerSandboxStartupConfig,
  WorkerStartupBaseConfig,
  WorkerStartupKind,
  WorkerSysStartupConfig,
  WorkerSysWhitelistMode,
} from '@/types/worker-startup-tool'

const defaultConsoleGRPCTarget = '127.0.0.1:50051'
const defaultHeartbeatIntervalSec = 5
const defaultHeartbeatJitterPct = 20
const defaultOutputLimitBytes = 1024 * 1024
const defaultTerminalLeaseMinSec = 60
const defaultTerminalLeaseMaxSec = 1800
const defaultTerminalLeaseDefaultSec = 60
const defaultPythonExecImage = 'ghcr.io/astral-sh/uv:python3.12-bookworm-slim'
const defaultTerminalExecImage = 'coolfan1024/onlyboxes-runtime:default'
const defaultSandboxMemoryMib = 256
const defaultSandboxCpus = 1
const defaultSandboxMaxProcesses = 128
const defaultTerminalExportMaxBytes = 0

export interface WorkerStartupPrefill {
  workerKind: WorkerStartupKind
  workerID: string
  workerSecret: string
  consoleGRPCTarget?: string
}

let pendingPrefill: WorkerStartupPrefill | null = null

export function setPrefill(data: WorkerStartupPrefill): void {
  pendingPrefill = data
}

export function consumePrefill(): WorkerStartupPrefill | null {
  const data = pendingPrefill
  pendingPrefill = null
  return data
}

interface CallTimeoutConfig {
  callTimeoutMode: WorkerCallTimeoutMode
  callTimeoutSec: number
  heartbeatIntervalSec: number
}

interface TerminalLeaseConfig {
  terminalLeaseMinSec: number
  terminalLeaseMaxSec: number
  terminalLeaseDefaultSec: number
}

/** Mirrors the worker-side default: ceil(2.5 x heartbeat interval). */
function derivedCallTimeoutSec(heartbeatIntervalSec: number): number {
  const heartbeat = parsePositiveInt(heartbeatIntervalSec, defaultHeartbeatIntervalSec).value
  return Math.floor((heartbeat * 5 + 1) / 2)
}

/**
 * Keeps `callTimeoutSec` in sync with the heartbeat interval while the field is in
 * auto mode, and exposes the derived value for display.
 */
export function useCallTimeoutSync(config: CallTimeoutConfig): ComputedRef<number> {
  const autoTimeout = computed(() => derivedCallTimeoutSec(config.heartbeatIntervalSec))

  watch(
    () => [config.callTimeoutMode, autoTimeout.value] as const,
    ([mode, timeout]) => {
      if (mode === 'auto') {
        config.callTimeoutSec = timeout
      }
    },
    { immediate: true },
  )

  return autoTimeout
}

/**
 * Enforces `min <= default <= max` for terminal lease durations as the user edits
 * any of the three inputs.
 */
export function useTerminalLeaseClamp(config: TerminalLeaseConfig): void {
  watch(
    () =>
      [
        config.terminalLeaseMinSec,
        config.terminalLeaseMaxSec,
        config.terminalLeaseDefaultSec,
      ] as const,
    ([min, max, current]) => {
      const normalizedMin = Number.isFinite(min) ? Math.floor(min) : Number.NaN
      const normalizedMax = Number.isFinite(max) ? Math.floor(max) : Number.NaN
      if (
        !Number.isFinite(normalizedMin) ||
        !Number.isFinite(normalizedMax) ||
        normalizedMin <= 0 ||
        normalizedMax <= 0
      ) {
        return
      }

      if (normalizedMax < normalizedMin) {
        config.terminalLeaseMaxSec = normalizedMin
        return
      }

      const normalizedDefault = Number.isFinite(current) ? Math.floor(current) : Number.NaN
      if (!Number.isFinite(normalizedDefault)) {
        return
      }
      if (normalizedDefault < normalizedMin) {
        config.terminalLeaseDefaultSec = normalizedMin
        return
      }
      if (normalizedDefault > normalizedMax) {
        config.terminalLeaseDefaultSec = normalizedMax
      }
    },
  )
}

type EnvEntryValue = string | number | boolean | string[]

type BuildState = {
  envEntries: Array<[string, EnvEntryValue]>
  errors: string[]
  warnings: string[]
}

const emptyBuildState = (): BuildState => ({
  envEntries: [],
  errors: [],
  warnings: [],
})

function parseBounded(
  value: number,
  fallback: number,
  opts: { floor?: boolean; min?: number; exclusiveMin?: number; max?: number },
): { value: number; valid: boolean } {
  if (!Number.isFinite(value)) {
    return { value: fallback, valid: false }
  }
  const n = opts.floor === false ? value : Math.floor(value)
  const okMin =
    opts.exclusiveMin !== undefined
      ? n > opts.exclusiveMin
      : opts.min === undefined || n >= opts.min
  const okMax = opts.max === undefined || n <= opts.max
  return Number.isFinite(n) && okMin && okMax
    ? { value: n, valid: true }
    : { value: fallback, valid: false }
}

const parsePositiveInt = (v: number, fb: number) => parseBounded(v, fb, { exclusiveMin: 0 })
const parsePositiveNumber = (v: number, fb: number) =>
  parseBounded(v, fb, { floor: false, exclusiveMin: 0 })
const parsePercentInt = (v: number, fb: number) => parseBounded(v, fb, { min: 0, max: 100 })
const parseNonNegativeInt = (v: number, fb: number) => parseBounded(v, fb, { min: 0 })

function checkNumeric(
  state: BuildState,
  parsed: { value: number; valid: boolean },
  errorMessage: string,
): number {
  if (!parsed.valid) {
    state.errors.push(errorMessage)
  }
  return parsed.value
}

function shellQuote(value: string): string {
  return `'${value.replace(/'/g, `'\\''`)}'`
}

function parseUniqueLineValues(input: string): string[] {
  if (input.trim() === '') {
    return []
  }
  const seen = new Set<string>()
  const result: string[] = []
  for (const line of input.split('\n')) {
    const trimmed = line.trim()
    if (trimmed !== '' && !seen.has(trimmed)) {
      seen.add(trimmed)
      result.push(trimmed)
    }
  }
  return result
}

function formatEnvValue(value: EnvEntryValue): string {
  return Array.isArray(value) ? JSON.stringify(value) : String(value)
}

function formatMultilineCommand(
  envEntries: Array<[string, EnvEntryValue]>,
  binaryPath: string,
): string {
  return [
    ...envEntries.map(([key, value]) => `${key}=${shellQuote(formatEnvValue(value))} \\`),
    shellQuote(binaryPath),
  ].join('\n')
}

function tomlString(value: string): string {
  const escaped = value
    .replace(/\\/g, '\\\\')
    .replace(/"/g, '\\"')
    .replace(/\n/g, '\\n')
    .replace(/\r/g, '\\r')
    .replace(/\t/g, '\\t')
  return `"${escaped}"`
}

function tomlValue(value: EnvEntryValue): string {
  if (typeof value === 'boolean' || typeof value === 'number') {
    return String(value)
  }
  if (Array.isArray(value)) {
    return `[${value.map(tomlString).join(', ')}]`
  }
  return tomlString(value)
}

function formatConfigToml(envEntries: Array<[string, EnvEntryValue]>): string {
  if (envEntries.length === 0) {
    return ''
  }
  const lines = envEntries.map(
    ([key, value]) => `${key.replace(/^WORKER_/, '').toLowerCase()} = ${tomlValue(value)}`,
  )
  return `${lines.join('\n')}\n`
}

function buildResult(state: BuildState, binaryPath: string): StartupCommandBuildResult {
  return {
    command: formatMultilineCommand(state.envEntries, binaryPath),
    configToml: formatConfigToml(state.envEntries),
    errors: state.errors,
    warnings: state.warnings,
  }
}

function formatTemporaryProbeCommand(config: WorkerSysStartupConfig): StartupCommandBuildResult {
  const errors: string[] = []
  const workerID = config.workerID.trim()
  const workerSecret = config.workerSecret.trim()
  const consoleGRPCTarget = config.consoleGRPCTarget.trim()
  const installerOrigin = config.temporaryProbeInstallerOrigin.trim().replace(/\/$/, '')
  const tag = config.temporaryProbeTag.trim()

  if (!workerID) errors.push('WORKER_ID is required.')
  if (!workerSecret) errors.push('WORKER_SECRET is required.')
  if (!consoleGRPCTarget) errors.push('WORKER_CONSOLE_GRPC_TARGET is required.')
  if (!installerOrigin) errors.push('Temporary Probe installer origin is required.')

  const args = [
    '--node-id',
    shellQuote(workerID),
    '--worker-secret',
    shellQuote(workerSecret),
    '--grpc-target',
    shellQuote(consoleGRPCTarget),
    '--console-insecure',
    config.consoleInsecure ? 'true' : 'false',
  ]
  if (tag) {
    args.push('--tag', shellQuote(tag))
  }

  return {
    command: `curl -fsSL ${shellQuote(`${installerOrigin}/static/worker-startup.sh`)} | bash -s -- ${args.join(' ')}`,
    configToml: '',
    errors,
    warnings: [],
  }
}

function appendCommonEnv(state: BuildState, config: WorkerStartupBaseConfig): void {
  const workerID = config.workerID.trim()
  const workerSecret = config.workerSecret.trim()
  const consoleGRPCTarget = config.consoleGRPCTarget.trim()
  const nodeName = config.nodeName.trim()

  if (!workerID) state.errors.push('WORKER_ID is required.')
  if (!workerSecret) state.errors.push('WORKER_SECRET is required.')
  if (!consoleGRPCTarget) state.errors.push('WORKER_CONSOLE_GRPC_TARGET is required.')
  if (!config.binaryPath.trim()) state.errors.push('Binary path is required.')

  const heartbeatSec = checkNumeric(
    state,
    parsePositiveInt(config.heartbeatIntervalSec, defaultHeartbeatIntervalSec),
    'WORKER_HEARTBEAT_INTERVAL_SEC must be a positive integer.',
  )
  const heartbeatJitter = checkNumeric(
    state,
    parsePercentInt(config.heartbeatJitterPct, defaultHeartbeatJitterPct),
    'WORKER_HEARTBEAT_JITTER_PCT must be an integer in [0, 100].',
  )

  const callTimeoutManual = parsePositiveInt(
    config.callTimeoutSec,
    derivedCallTimeoutSec(heartbeatSec),
  )
  if (config.callTimeoutMode === 'manual') {
    if (!callTimeoutManual.valid) {
      state.errors.push('WORKER_CALL_TIMEOUT_SEC must be a positive integer in manual mode.')
    } else if (callTimeoutManual.value < heartbeatSec * 2) {
      state.warnings.push(
        'WORKER_CALL_TIMEOUT_SEC is lower than 2 * WORKER_HEARTBEAT_INTERVAL_SEC; timeout may be too aggressive.',
      )
    }
  }

  state.envEntries.push(['WORKER_CONSOLE_GRPC_TARGET', consoleGRPCTarget])
  if (config.consoleInsecure) state.envEntries.push(['WORKER_CONSOLE_INSECURE', true])
  state.envEntries.push(
    ['WORKER_ID', workerID],
    ['WORKER_SECRET', workerSecret],
    ['WORKER_HEARTBEAT_INTERVAL_SEC', heartbeatSec],
    ['WORKER_HEARTBEAT_JITTER_PCT', heartbeatJitter],
  )
  if (config.callTimeoutMode === 'manual') {
    state.envEntries.push(['WORKER_CALL_TIMEOUT_SEC', callTimeoutManual.value])
  }
  if (nodeName) state.envEntries.push(['WORKER_NODE_NAME', nodeName])
}

function createBaseStartupConfig(binaryPath: string): WorkerStartupBaseConfig {
  return {
    workerID: '',
    workerSecret: '',
    consoleGRPCTarget: defaultConsoleGRPCTarget,
    consoleInsecure: false,
    heartbeatIntervalSec: defaultHeartbeatIntervalSec,
    heartbeatJitterPct: defaultHeartbeatJitterPct,
    callTimeoutMode: 'auto',
    callTimeoutSec: derivedCallTimeoutSec(defaultHeartbeatIntervalSec),
    binaryPath,
    nodeName: '',
  }
}

function createSandboxStartupDefaults(binaryPath: string): WorkerSandboxStartupConfig {
  return {
    ...createBaseStartupConfig(binaryPath),
    pythonExecMemoryMib: defaultSandboxMemoryMib,
    pythonExecCpus: defaultSandboxCpus,
    pythonExecMaxProcesses: defaultSandboxMaxProcesses,
    terminalExecMemoryMib: defaultSandboxMemoryMib,
    terminalExecCpus: defaultSandboxCpus,
    terminalExecMaxProcesses: defaultSandboxMaxProcesses,
    terminalLeaseMinSec: defaultTerminalLeaseMinSec,
    terminalLeaseMaxSec: defaultTerminalLeaseMaxSec,
    terminalLeaseDefaultSec: defaultTerminalLeaseDefaultSec,
    terminalOutputLimitBytes: defaultOutputLimitBytes,
    terminalExportMaxBytes: defaultTerminalExportMaxBytes,
  }
}

export function createDefaultWorkerDockerStartupConfig(): WorkerDockerStartupConfig {
  return {
    ...createSandboxStartupDefaults('./onlyboxes-worker-docker'),
    pythonExecDockerImage: defaultPythonExecImage,
    terminalExecDockerImage: defaultTerminalExecImage,
  }
}

export function createDefaultWorkerSysStartupConfig(): WorkerSysStartupConfig {
  return {
    ...createBaseStartupConfig('./onlyboxes-worker-sys'),
    startupPreset: 'custom',
    temporaryProbeInstallerOrigin: '',
    temporaryProbeTag: '',
    computerUseOutputLimitBytes: defaultOutputLimitBytes,
    computerUseCommandWhitelistMode: 'exact',
    computerUseCommandWhitelistText: '',
    readImageAllowedPathsText: '',
  }
}

export function createDefaultWorkerBoxliteStartupConfig(): WorkerBoxliteStartupConfig {
  return {
    ...createSandboxStartupDefaults('./onlyboxes-worker-boxlite'),
    boxliteHome: '',
    pythonExecBoxliteImage: defaultPythonExecImage,
    terminalExecBoxliteImage: defaultTerminalExecImage,
  }
}

type NumericFieldCheck = readonly [
  envKey: string,
  raw: number,
  fallback: number,
  parse: (v: number, fb: number) => { value: number; valid: boolean },
  constraint: string,
]

function appendNumericChecks(state: BuildState, checks: ReadonlyArray<NumericFieldCheck>): void {
  for (const [envKey, raw, fallback, parse, constraint] of checks) {
    const value = checkNumeric(state, parse(raw, fallback), `${envKey} must be a ${constraint}.`)
    state.envEntries.push([envKey, value])
  }
}

function buildSandboxStartupCommand(
  config: WorkerSandboxStartupConfig,
  spec: {
    imageEnvSuffix: 'DOCKER' | 'BOXLITE'
    pythonImage: string
    terminalImage: string
    integerCpus: boolean
    extraPrefixEnv?: Array<[string, EnvEntryValue]>
  },
): StartupCommandBuildResult {
  const state = emptyBuildState()
  appendCommonEnv(state, config)

  const pythonImageKey = `WORKER_PYTHON_EXEC_${spec.imageEnvSuffix}_IMAGE`
  const terminalImageKey = `WORKER_TERMINAL_EXEC_${spec.imageEnvSuffix}_IMAGE`
  const pythonImage = spec.pythonImage.trim()
  const terminalImage = spec.terminalImage.trim()
  if (!pythonImage) state.errors.push(`${pythonImageKey} is required.`)
  if (!terminalImage) state.errors.push(`${terminalImageKey} is required.`)

  const parseCpu = spec.integerCpus ? parsePositiveInt : parsePositiveNumber
  const cpuConstraint = spec.integerCpus ? 'positive integer' : 'positive number'

  if (spec.extraPrefixEnv) {
    state.envEntries.push(...spec.extraPrefixEnv)
  }

  state.envEntries.push([pythonImageKey, pythonImage])
  appendNumericChecks(state, [
    [
      'WORKER_PYTHON_EXEC_MEMORY_MIB',
      config.pythonExecMemoryMib,
      defaultSandboxMemoryMib,
      parsePositiveInt,
      'positive integer',
    ],
    ['WORKER_PYTHON_EXEC_CPUS', config.pythonExecCpus, defaultSandboxCpus, parseCpu, cpuConstraint],
    [
      'WORKER_PYTHON_EXEC_MAX_PROCESSES',
      config.pythonExecMaxProcesses,
      defaultSandboxMaxProcesses,
      parsePositiveInt,
      'positive integer',
    ],
  ])

  state.envEntries.push([terminalImageKey, terminalImage])
  appendNumericChecks(state, [
    [
      'WORKER_TERMINAL_EXEC_MEMORY_MIB',
      config.terminalExecMemoryMib,
      defaultSandboxMemoryMib,
      parsePositiveInt,
      'positive integer',
    ],
    [
      'WORKER_TERMINAL_EXEC_CPUS',
      config.terminalExecCpus,
      defaultSandboxCpus,
      parseCpu,
      cpuConstraint,
    ],
    [
      'WORKER_TERMINAL_EXEC_MAX_PROCESSES',
      config.terminalExecMaxProcesses,
      defaultSandboxMaxProcesses,
      parsePositiveInt,
      'positive integer',
    ],
  ])

  const leaseMin = checkNumeric(
    state,
    parsePositiveInt(config.terminalLeaseMinSec, defaultTerminalLeaseMinSec),
    'WORKER_TERMINAL_LEASE_MIN_SEC must be a positive integer.',
  )
  const leaseMaxRaw = checkNumeric(
    state,
    parsePositiveInt(config.terminalLeaseMaxSec, defaultTerminalLeaseMaxSec),
    'WORKER_TERMINAL_LEASE_MAX_SEC must be a positive integer.',
  )
  const leaseMax = Math.max(leaseMin, leaseMaxRaw)
  if (leaseMaxRaw < leaseMin) {
    state.warnings.push(
      'WORKER_TERMINAL_LEASE_MAX_SEC was lower than WORKER_TERMINAL_LEASE_MIN_SEC and was raised automatically.',
    )
  }
  const leaseDefaultRaw = checkNumeric(
    state,
    parsePositiveInt(config.terminalLeaseDefaultSec, defaultTerminalLeaseDefaultSec),
    'WORKER_TERMINAL_LEASE_DEFAULT_SEC must be a positive integer.',
  )
  const leaseDefault = Math.max(leaseMin, Math.min(leaseMax, leaseDefaultRaw))
  state.envEntries.push(
    ['WORKER_TERMINAL_LEASE_MIN_SEC', leaseMin],
    ['WORKER_TERMINAL_LEASE_MAX_SEC', leaseMax],
    ['WORKER_TERMINAL_LEASE_DEFAULT_SEC', leaseDefault],
  )

  appendNumericChecks(state, [
    [
      'WORKER_TERMINAL_OUTPUT_LIMIT_BYTES',
      config.terminalOutputLimitBytes,
      defaultOutputLimitBytes,
      parsePositiveInt,
      'positive integer',
    ],
    [
      'WORKER_TERMINAL_EXPORT_MAX_BYTES',
      config.terminalExportMaxBytes,
      defaultTerminalExportMaxBytes,
      parseNonNegativeInt,
      'non-negative integer',
    ],
  ])

  return buildResult(state, config.binaryPath.trim())
}

export function buildWorkerDockerStartupCommand(
  config: WorkerDockerStartupConfig,
): StartupCommandBuildResult {
  return buildSandboxStartupCommand(config, {
    imageEnvSuffix: 'DOCKER',
    pythonImage: config.pythonExecDockerImage,
    terminalImage: config.terminalExecDockerImage,
    integerCpus: false,
  })
}

export function buildWorkerBoxliteStartupCommand(
  config: WorkerBoxliteStartupConfig,
): StartupCommandBuildResult {
  const boxliteHome = config.boxliteHome.trim()
  return buildSandboxStartupCommand(config, {
    imageEnvSuffix: 'BOXLITE',
    pythonImage: config.pythonExecBoxliteImage,
    terminalImage: config.terminalExecBoxliteImage,
    integerCpus: true,
    extraPrefixEnv: boxliteHome ? [['WORKER_BOXLITE_HOME', boxliteHome]] : undefined,
  })
}

export function buildWorkerSysStartupCommand(
  config: WorkerSysStartupConfig,
): StartupCommandBuildResult {
  if (config.startupPreset === 'temporary-probe') {
    return formatTemporaryProbeCommand(config)
  }

  const state = emptyBuildState()
  appendCommonEnv(state, config)

  const outputLimit = checkNumeric(
    state,
    parsePositiveInt(config.computerUseOutputLimitBytes, defaultOutputLimitBytes),
    'WORKER_COMPUTER_USE_OUTPUT_LIMIT_BYTES must be a positive integer.',
  )
  const whitelistMode: WorkerSysWhitelistMode =
    config.computerUseCommandWhitelistMode === 'prefix' ||
    config.computerUseCommandWhitelistMode === 'allow_all'
      ? config.computerUseCommandWhitelistMode
      : 'exact'
  const whitelistEntries = parseUniqueLineValues(config.computerUseCommandWhitelistText)
  const readImageAllowedPaths = parseUniqueLineValues(config.readImageAllowedPathsText)

  if (whitelistMode === 'allow_all') {
    state.warnings.push(
      'WORKER_COMPUTER_USE_COMMAND_WHITELIST_MODE=allow_all approves all commands and disables whitelist checks.',
    )
  }
  if (whitelistMode !== 'allow_all' && whitelistEntries.length === 0) {
    state.warnings.push(
      'WORKER_COMPUTER_USE_COMMAND_WHITELIST is empty; exact/prefix mode will block all commands.',
    )
  }
  if (readImageAllowedPaths.length === 0) {
    state.warnings.push(
      'WORKER_READ_IMAGE_ALLOWED_PATHS is empty; readImage access will be denied by default.',
    )
  }

  state.envEntries.push(
    ['WORKER_COMPUTER_USE_OUTPUT_LIMIT_BYTES', outputLimit],
    ['WORKER_COMPUTER_USE_COMMAND_WHITELIST_MODE', whitelistMode],
  )
  if (whitelistMode !== 'allow_all' && whitelistEntries.length > 0) {
    state.envEntries.push(['WORKER_COMPUTER_USE_COMMAND_WHITELIST', whitelistEntries])
  }
  if (readImageAllowedPaths.length > 0) {
    state.envEntries.push(['WORKER_READ_IMAGE_ALLOWED_PATHS', readImageAllowedPaths])
  }

  return buildResult(state, config.binaryPath.trim())
}

export interface WorkerStartupToolInitialValues {
  workerKind?: WorkerStartupKind
  workerID?: string
  workerSecret?: string
  consoleGRPCTarget?: string
}

export function useWorkerStartupTool(initial?: WorkerStartupToolInitialValues) {
  const workerKind = ref<WorkerStartupKind>(initial?.workerKind ?? 'worker-docker')
  const workerDockerConfig = reactive<WorkerDockerStartupConfig>(
    createDefaultWorkerDockerStartupConfig(),
  )
  const workerBoxliteConfig = reactive<WorkerBoxliteStartupConfig>(
    createDefaultWorkerBoxliteStartupConfig(),
  )
  const workerSysConfig = reactive<WorkerSysStartupConfig>(createDefaultWorkerSysStartupConfig())

  if (initial) {
    const target =
      workerKind.value === 'worker-docker'
        ? workerDockerConfig
        : workerKind.value === 'worker-boxlite'
          ? workerBoxliteConfig
          : workerSysConfig
    if (initial.workerID !== undefined) target.workerID = initial.workerID
    if (initial.workerSecret !== undefined) target.workerSecret = initial.workerSecret
    if (initial.consoleGRPCTarget !== undefined)
      target.consoleGRPCTarget = initial.consoleGRPCTarget
  }

  const currentBuildResult = computed<StartupCommandBuildResult>(() => {
    if (workerKind.value === 'worker-docker') {
      return buildWorkerDockerStartupCommand(workerDockerConfig)
    }
    if (workerKind.value === 'worker-boxlite') {
      return buildWorkerBoxliteStartupCommand(workerBoxliteConfig)
    }
    return buildWorkerSysStartupCommand(workerSysConfig)
  })

  const commandText = computed(() => currentBuildResult.value.command)
  const configTomlText = computed(() => currentBuildResult.value.configToml)
  const errorMessages = computed(() => currentBuildResult.value.errors)
  const warningMessages = computed(() => currentBuildResult.value.warnings)
  const canCopyCommand = computed(
    () => errorMessages.value.length === 0 && commandText.value.trim().length > 0,
  )
  const canDownloadConfigFile = computed(
    () => errorMessages.value.length === 0 && configTomlText.value.trim().length > 0,
  )

  function selectTemporaryProbePreset(): void {
    workerKind.value = 'worker-sys'
    const hasWindow = typeof window !== 'undefined'
    workerSysConfig.startupPreset = 'temporary-probe'
    workerSysConfig.consoleGRPCTarget = hasWindow ? `${window.location.hostname}:50051` : ':50051'
    workerSysConfig.consoleInsecure = true
    workerSysConfig.temporaryProbeInstallerOrigin = hasWindow ? window.location.origin : ''
  }

  return {
    workerKind,
    workerDockerConfig,
    workerBoxliteConfig,
    workerSysConfig,
    commandText,
    configTomlText,
    errorMessages,
    warningMessages,
    canCopyCommand,
    canDownloadConfigFile,
    selectTemporaryProbePreset,
  }
}
