import { computed, reactive, ref } from 'vue'

import { derivedCallTimeoutSec } from '@/composables/useWorkerConfigConstraints'
import type {
  StartupCommandBuildResult,
  WorkerBoxliteStartupConfig,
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
const defaultTemporaryProbeNodeName = 'Temporary Probe'

type BuildState = {
  envEntries: Array<[string, string]>
  labelEntries: Array<[string, string]>
  errors: string[]
  warnings: string[]
}

const emptyBuildState = (): BuildState => ({
  envEntries: [],
  labelEntries: [],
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

function parseLabelsCSV(input: string): {
  value: string
  entries: Array<[string, string]>
  invalidCount: number
} {
  if (input.trim() === '') {
    return { value: '', entries: [], invalidCount: 0 }
  }

  const entries: Array<[string, string]> = []
  const entryIndexByKey = new Map<string, number>()
  let invalidCount = 0

  for (const rawLine of input.split('\n')) {
    const line = rawLine.trim()
    if (line === '') {
      continue
    }
    const sep = line.indexOf('=')
    const key = sep > 0 ? line.slice(0, sep).trim() : ''
    if (!key) {
      invalidCount += 1
      continue
    }
    const value = line.slice(sep + 1).trim()
    const existing = entryIndexByKey.get(key)
    if (existing === undefined) {
      entryIndexByKey.set(key, entries.length)
      entries.push([key, value])
    } else {
      entries[existing] = [key, value]
    }
  }

  return {
    value: entries.map(([k, v]) => `${k}=${v}`).join(','),
    entries,
    invalidCount,
  }
}

function formatMultilineCommand(envEntries: Array<[string, string]>, binaryPath: string): string {
  return [
    ...envEntries.map(([key, value]) => `${key}=${shellQuote(value)} \\`),
    shellQuote(binaryPath),
  ].join('\n')
}

const numericEnvKeySuffixes = [
  '_SEC',
  '_PCT',
  '_BYTES',
  '_MIB',
  '_CPUS',
  '_MAX_PROCESSES',
  '_MAX_INFLIGHT',
]

function tomlString(value: string): string {
  const escaped = value
    .replace(/\\/g, '\\\\')
    .replace(/"/g, '\\"')
    .replace(/\n/g, '\\n')
    .replace(/\r/g, '\\r')
    .replace(/\t/g, '\\t')
  return `"${escaped}"`
}

function tomlValue(envKey: string, value: string): string {
  if (value === 'true' || value === 'false') {
    return value
  }
  if (numericEnvKeySuffixes.some((s) => envKey.endsWith(s)) && /^\d+(\.\d+)?$/.test(value)) {
    return value
  }
  if (value.startsWith('[')) {
    try {
      const parsed: unknown = JSON.parse(value)
      if (Array.isArray(parsed)) {
        return `[${parsed.map((item) => tomlString(String(item))).join(', ')}]`
      }
    } catch {
      // fall through to the string form
    }
  }
  return tomlString(value)
}

function formatConfigToml(
  envEntries: Array<[string, string]>,
  labelEntries: Array<[string, string]>,
): string {
  const lines = envEntries
    .filter(([key]) => key !== 'WORKER_LABELS')
    .map(
      ([key, value]) => `${key.replace(/^WORKER_/, '').toLowerCase()} = ${tomlValue(key, value)}`,
    )

  if (labelEntries.length > 0) {
    lines.push('', '[labels]')
    for (const [key, value] of labelEntries) {
      const tableKey = /^[A-Za-z0-9_-]+$/.test(key) ? key : tomlString(key)
      lines.push(`${tableKey} = ${tomlString(value)}`)
    }
  }

  return lines.length > 0 ? `${lines.join('\n')}\n` : ''
}

function buildResult(state: BuildState, binaryPath: string): StartupCommandBuildResult {
  return {
    command: formatMultilineCommand(state.envEntries, binaryPath),
    configToml: formatConfigToml(state.envEntries, state.labelEntries),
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
  const labels = parseLabelsCSV(config.labelsText)
  state.labelEntries = labels.entries

  if (!workerID) state.errors.push('WORKER_ID is required.')
  if (!workerSecret) state.errors.push('WORKER_SECRET is required.')
  if (!consoleGRPCTarget) state.errors.push('WORKER_CONSOLE_GRPC_TARGET is required.')
  if (!config.binaryPath.trim()) state.errors.push('Binary path is required.')
  if (labels.invalidCount > 0) {
    state.warnings.push(
      `Ignored ${labels.invalidCount} invalid WORKER_LABELS line(s). Expected "key=value".`,
    )
  }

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
  if (config.consoleInsecure) state.envEntries.push(['WORKER_CONSOLE_INSECURE', 'true'])
  state.envEntries.push(
    ['WORKER_ID', workerID],
    ['WORKER_SECRET', workerSecret],
    ['WORKER_HEARTBEAT_INTERVAL_SEC', String(heartbeatSec)],
    ['WORKER_HEARTBEAT_JITTER_PCT', String(heartbeatJitter)],
  )
  if (config.callTimeoutMode === 'manual') {
    state.envEntries.push(['WORKER_CALL_TIMEOUT_SEC', String(callTimeoutManual.value)])
  }
  if (nodeName) state.envEntries.push(['WORKER_NODE_NAME', nodeName])
  if (labels.value) state.envEntries.push(['WORKER_LABELS', labels.value])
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
    labelsText: '',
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

function buildSandboxStartupCommand(
  config: WorkerSandboxStartupConfig,
  spec: {
    imageEnvSuffix: 'DOCKER' | 'BOXLITE'
    pythonImage: string
    terminalImage: string
    integerCpus: boolean
    extraPrefixEnv?: Array<[string, string]>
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
  const cpuUnit = spec.integerCpus ? 'integer' : 'number'

  const pythonMem = checkNumeric(
    state,
    parsePositiveInt(config.pythonExecMemoryMib, defaultSandboxMemoryMib),
    'WORKER_PYTHON_EXEC_MEMORY_MIB must be a positive integer.',
  )
  const pythonCpus = checkNumeric(
    state,
    parseCpu(config.pythonExecCpus, defaultSandboxCpus),
    `WORKER_PYTHON_EXEC_CPUS must be a positive ${cpuUnit}.`,
  )
  const pythonProcs = checkNumeric(
    state,
    parsePositiveInt(config.pythonExecMaxProcesses, defaultSandboxMaxProcesses),
    'WORKER_PYTHON_EXEC_MAX_PROCESSES must be a positive integer.',
  )
  const terminalMem = checkNumeric(
    state,
    parsePositiveInt(config.terminalExecMemoryMib, defaultSandboxMemoryMib),
    'WORKER_TERMINAL_EXEC_MEMORY_MIB must be a positive integer.',
  )
  const terminalCpus = checkNumeric(
    state,
    parseCpu(config.terminalExecCpus, defaultSandboxCpus),
    `WORKER_TERMINAL_EXEC_CPUS must be a positive ${cpuUnit}.`,
  )
  const terminalProcs = checkNumeric(
    state,
    parsePositiveInt(config.terminalExecMaxProcesses, defaultSandboxMaxProcesses),
    'WORKER_TERMINAL_EXEC_MAX_PROCESSES must be a positive integer.',
  )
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
  const outputLimit = checkNumeric(
    state,
    parsePositiveInt(config.terminalOutputLimitBytes, defaultOutputLimitBytes),
    'WORKER_TERMINAL_OUTPUT_LIMIT_BYTES must be a positive integer.',
  )
  const exportMax = checkNumeric(
    state,
    parseNonNegativeInt(config.terminalExportMaxBytes, defaultTerminalExportMaxBytes),
    'WORKER_TERMINAL_EXPORT_MAX_BYTES must be a non-negative integer.',
  )

  if (spec.extraPrefixEnv) {
    state.envEntries.push(...spec.extraPrefixEnv)
  }
  state.envEntries.push(
    [pythonImageKey, pythonImage],
    ['WORKER_PYTHON_EXEC_MEMORY_MIB', String(pythonMem)],
    ['WORKER_PYTHON_EXEC_CPUS', String(pythonCpus)],
    ['WORKER_PYTHON_EXEC_MAX_PROCESSES', String(pythonProcs)],
    [terminalImageKey, terminalImage],
    ['WORKER_TERMINAL_EXEC_MEMORY_MIB', String(terminalMem)],
    ['WORKER_TERMINAL_EXEC_CPUS', String(terminalCpus)],
    ['WORKER_TERMINAL_EXEC_MAX_PROCESSES', String(terminalProcs)],
    ['WORKER_TERMINAL_LEASE_MIN_SEC', String(leaseMin)],
    ['WORKER_TERMINAL_LEASE_MAX_SEC', String(leaseMax)],
    ['WORKER_TERMINAL_LEASE_DEFAULT_SEC', String(leaseDefault)],
    ['WORKER_TERMINAL_OUTPUT_LIMIT_BYTES', String(outputLimit)],
    ['WORKER_TERMINAL_EXPORT_MAX_BYTES', String(exportMax)],
  )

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
    ['WORKER_COMPUTER_USE_OUTPUT_LIMIT_BYTES', String(outputLimit)],
    ['WORKER_COMPUTER_USE_COMMAND_WHITELIST_MODE', whitelistMode],
  )
  if (whitelistMode !== 'allow_all' && whitelistEntries.length > 0) {
    state.envEntries.push([
      'WORKER_COMPUTER_USE_COMMAND_WHITELIST',
      JSON.stringify(whitelistEntries),
    ])
  }
  if (readImageAllowedPaths.length > 0) {
    state.envEntries.push([
      'WORKER_READ_IMAGE_ALLOWED_PATHS',
      JSON.stringify(readImageAllowedPaths),
    ])
  }

  return buildResult(state, config.binaryPath.trim())
}

export function getCurrentSiteTemporaryProbeValues(): { origin: string; grpcTarget: string } {
  if (typeof window === 'undefined') {
    return { origin: '', grpcTarget: ':50051' }
  }
  return { origin: window.location.origin, grpcTarget: `${window.location.hostname}:50051` }
}

export function applyTemporaryProbePreset(config: WorkerSysStartupConfig): void {
  const { origin, grpcTarget } = getCurrentSiteTemporaryProbeValues()
  config.startupPreset = 'temporary-probe'
  config.consoleGRPCTarget = grpcTarget
  config.consoleInsecure = true
  config.nodeName = defaultTemporaryProbeNodeName
  config.computerUseCommandWhitelistMode = 'allow_all'
  config.computerUseCommandWhitelistText = ''
  config.readImageAllowedPathsText = '/'
  config.temporaryProbeInstallerOrigin = origin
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
    applyTemporaryProbePreset(workerSysConfig)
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
