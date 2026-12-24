export type WorkerStartupKind = 'worker-docker' | 'worker-boxlite' | 'worker-sys'

export type WorkerCallTimeoutMode = 'auto' | 'manual'

export type WorkerSysWhitelistMode = 'exact' | 'prefix' | 'allow_all'

export type WorkerSysStartupPreset = 'custom' | 'temporary-probe'

export interface WorkerStartupBaseConfig {
  workerID: string
  workerSecret: string
  consoleGRPCTarget: string
  consoleInsecure: boolean
  heartbeatIntervalSec: number
  heartbeatJitterPct: number
  callTimeoutMode: WorkerCallTimeoutMode
  callTimeoutSec: number
  binaryPath: string
  nodeName: string
  labelsText: string
}

export interface WorkerSandboxStartupConfig extends WorkerStartupBaseConfig {
  pythonExecMemoryMib: number
  pythonExecCpus: number
  pythonExecMaxProcesses: number
  terminalExecMemoryMib: number
  terminalExecCpus: number
  terminalExecMaxProcesses: number
  terminalLeaseMinSec: number
  terminalLeaseMaxSec: number
  terminalLeaseDefaultSec: number
  terminalOutputLimitBytes: number
  terminalExportMaxBytes: number
}

export interface WorkerDockerStartupConfig extends WorkerSandboxStartupConfig {
  pythonExecDockerImage: string
  terminalExecDockerImage: string
}

export interface WorkerBoxliteStartupConfig extends WorkerSandboxStartupConfig {
  boxliteHome: string
  pythonExecBoxliteImage: string
  terminalExecBoxliteImage: string
}

export interface WorkerSysStartupConfig extends WorkerStartupBaseConfig {
  startupPreset: WorkerSysStartupPreset
  temporaryProbeInstallerOrigin: string
  temporaryProbeTag: string
  computerUseOutputLimitBytes: number
  computerUseCommandWhitelistMode: WorkerSysWhitelistMode
  computerUseCommandWhitelistText: string
  readImageAllowedPathsText: string
}

export interface StartupCommandBuildResult {
  command: string
  configToml: string
  errors: string[]
  warnings: string[]
}
