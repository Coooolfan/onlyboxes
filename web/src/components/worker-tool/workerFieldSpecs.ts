export interface WorkerFieldSpec {
  /** Property name on the runtime config object. */
  key: string
  /** Environment variable or human label rendered above the control. */
  label: string
  hint: string
  kind: 'text' | 'number'
  min?: number
  max?: number
  step?: number
  span?: boolean
}

const heartbeatFields: WorkerFieldSpec[] = [
  {
    key: 'heartbeatIntervalSec',
    label: 'WORKER_HEARTBEAT_INTERVAL_SEC',
    hint: 'Heartbeat interval in seconds; must be positive.',
    kind: 'number',
    min: 1,
  },
  {
    key: 'heartbeatJitterPct',
    label: 'WORKER_HEARTBEAT_JITTER_PCT',
    hint: 'Random jitter percent applied to heartbeat scheduling.',
    kind: 'number',
    min: 0,
    max: 100,
  },
]

const terminalLeaseFields: WorkerFieldSpec[] = [
  {
    key: 'terminalLeaseMinSec',
    label: 'WORKER_TERMINAL_LEASE_MIN_SEC',
    hint: 'Minimum lease duration for terminal sessions.',
    kind: 'number',
    min: 1,
  },
  {
    key: 'terminalLeaseMaxSec',
    label: 'WORKER_TERMINAL_LEASE_MAX_SEC',
    hint: 'Maximum lease duration. Auto-raised to min if lower.',
    kind: 'number',
    min: 1,
  },
  {
    key: 'terminalLeaseDefaultSec',
    label: 'WORKER_TERMINAL_LEASE_DEFAULT_SEC',
    hint: 'Default lease; clamped into [min, max] range.',
    kind: 'number',
    min: 1,
  },
  {
    key: 'terminalOutputLimitBytes',
    label: 'WORKER_TERMINAL_OUTPUT_LIMIT_BYTES',
    hint: 'Per-stream stdout/stderr truncation limit in bytes.',
    kind: 'number',
    min: 1,
  },
]

function createSandboxAdvancedFields(opts: {
  imageKeyPrefix: 'Docker' | 'Boxlite'
  envSuffix: 'DOCKER' | 'BOXLITE'
  unit: string
  fractionalCpus?: boolean
  exportSpan?: boolean
}): WorkerFieldSpec[] {
  const cpuStep = opts.fractionalCpus ? { min: 0.1, step: 0.1 } : { min: 1 }
  return [
    ...heartbeatFields,
    {
      key: `pythonExec${opts.imageKeyPrefix}Image`,
      label: `WORKER_PYTHON_EXEC_${opts.envSuffix}_IMAGE`,
      hint: `Image used for pythonExec ${opts.unit}.`,
      kind: 'text',
    },
    {
      key: `terminalExec${opts.imageKeyPrefix}Image`,
      label: `WORKER_TERMINAL_EXEC_${opts.envSuffix}_IMAGE`,
      hint: `Image used for terminalExec ${opts.unit}.`,
      kind: 'text',
    },
    {
      key: 'pythonExecMemoryMib',
      label: 'WORKER_PYTHON_EXEC_MEMORY_MIB',
      hint: `Memory limit for pythonExec ${opts.unit} in MiB.`,
      kind: 'number',
      min: 1,
    },
    {
      key: 'terminalExecMemoryMib',
      label: 'WORKER_TERMINAL_EXEC_MEMORY_MIB',
      hint: `Memory limit for terminalExec ${opts.unit} in MiB.`,
      kind: 'number',
      min: 1,
    },
    {
      key: 'pythonExecCpus',
      label: 'WORKER_PYTHON_EXEC_CPUS',
      hint: `CPU limit for pythonExec ${opts.unit}.`,
      kind: 'number',
      ...cpuStep,
    },
    {
      key: 'terminalExecCpus',
      label: 'WORKER_TERMINAL_EXEC_CPUS',
      hint: `CPU limit for terminalExec ${opts.unit}.`,
      kind: 'number',
      ...cpuStep,
    },
    {
      key: 'pythonExecMaxProcesses',
      label: 'WORKER_PYTHON_EXEC_MAX_PROCESSES',
      hint: `Maximum process count inside pythonExec ${opts.unit}.`,
      kind: 'number',
      min: 1,
    },
    {
      key: 'terminalExecMaxProcesses',
      label: 'WORKER_TERMINAL_EXEC_MAX_PROCESSES',
      hint: `Maximum process count inside terminalExec ${opts.unit}.`,
      kind: 'number',
      min: 1,
    },
    ...terminalLeaseFields,
    {
      key: 'terminalExportMaxBytes',
      label: 'WORKER_TERMINAL_EXPORT_MAX_BYTES',
      hint: 'Maximum export file size in bytes; 0 disables the limit.',
      kind: 'number',
      min: 0,
      span: opts.exportSpan,
    },
  ]
}

export const dockerAdvancedFields = createSandboxAdvancedFields({
  imageKeyPrefix: 'Docker',
  envSuffix: 'DOCKER',
  unit: 'containers',
  fractionalCpus: true,
})

export const boxliteAdvancedFields = createSandboxAdvancedFields({
  imageKeyPrefix: 'Boxlite',
  envSuffix: 'BOXLITE',
  unit: 'boxes',
  exportSpan: true,
})

export const sysAdvancedNumberFields: WorkerFieldSpec[] = [
  ...heartbeatFields,
  {
    key: 'computerUseOutputLimitBytes',
    label: 'WORKER_COMPUTER_USE_OUTPUT_LIMIT_BYTES',
    hint: 'Per-stream stdout/stderr truncation limit in bytes.',
    kind: 'number',
    min: 1,
  },
]
