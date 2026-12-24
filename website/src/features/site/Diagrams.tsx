import { useState } from 'react'
import architectureDarkUrl from '../../../../static/architecture-dark.svg?url'
import architectureUrl from '../../../../static/architecture.svg?url'
import architectureZhCnDarkUrl from '../../../../static/architecture.zh-CN-dark.svg?url'
import architectureZhCnUrl from '../../../../static/architecture.zh-CN.svg?url'
import storageDarkUrl from '../../../../static/persistent-storage-arch-dark.svg?url'
import storageUrl from '../../../../static/persistent-storage-arch.svg?url'
import storageZhCnDarkUrl from '../../../../static/persistent-storage-arch.zh-CN-dark.svg?url'
import storageZhCnUrl from '../../../../static/persistent-storage-arch.zh-CN.svg?url'
import dockerDarkUrl from '../../../../static/public-preview-seq-docker-dark.svg?url'
import dockerUrl from '../../../../static/public-preview-seq-docker.svg?url'
import dockerZhCnDarkUrl from '../../../../static/public-preview-seq-docker.zh-CN-dark.svg?url'
import dockerZhCnUrl from '../../../../static/public-preview-seq-docker.zh-CN.svg?url'
import e2bDarkUrl from '../../../../static/public-preview-seq-e2b-dark.svg?url'
import e2bUrl from '../../../../static/public-preview-seq-e2b.svg?url'
import e2bZhCnDarkUrl from '../../../../static/public-preview-seq-e2b.zh-CN-dark.svg?url'
import e2bZhCnUrl from '../../../../static/public-preview-seq-e2b.zh-CN.svg?url'
import type { DocsLocale } from '../docs/registry'
import { useSiteContext } from './SiteContext'

type ThemedUrls = Record<DocsLocale, { light: string; dark: string }>

interface ThemedDiagramProps {
  urls: ThemedUrls
  alt: Record<DocsLocale, string>
  width: number
  height: number
  className?: string
  eager?: boolean
}

function ThemedDiagram({ urls, alt, width, height, className = '', eager = false }: ThemedDiagramProps) {
  const { isDark, locale } = useSiteContext()
  return (
    <img
      src={urls[locale][isDark ? 'dark' : 'light']}
      alt={alt[locale]}
      width={width}
      height={height}
      loading={eager ? 'eager' : 'lazy'}
      fetchPriority={eager ? 'high' : 'auto'}
      className={`block h-auto w-full ${className}`.trim()}
    />
  )
}

const architectureUrls: ThemedUrls = {
  en: { light: architectureUrl, dark: architectureDarkUrl },
  'zh-CN': { light: architectureZhCnUrl, dark: architectureZhCnDarkUrl },
}

const storageUrls: ThemedUrls = {
  en: { light: storageUrl, dark: storageDarkUrl },
  'zh-CN': { light: storageZhCnUrl, dark: storageZhCnDarkUrl },
}

const previewFlows = {
  docker: {
    label: 'Docker / Boxlite',
    urls: {
      en: { light: dockerUrl, dark: dockerDarkUrl },
      'zh-CN': { light: dockerZhCnUrl, dark: dockerZhCnDarkUrl },
    },
  },
  e2b: {
    label: 'E2B',
    urls: {
      en: { light: e2bUrl, dark: e2bDarkUrl },
      'zh-CN': { light: e2bZhCnUrl, dark: e2bZhCnDarkUrl },
    },
  },
} as const

export function ArchitectureDiagram({ className, eager }: { className?: string; eager?: boolean }) {
  return (
    <ThemedDiagram
      urls={architectureUrls}
      alt={{ en: 'OnlyBoxes architecture', 'zh-CN': 'OnlyBoxes 架构图' }}
      width={1200}
      height={480}
      className={className}
      eager={eager}
    />
  )
}

export function PersistentStorageDiagram({ className }: { className?: string }) {
  return (
    <ThemedDiagram
      urls={storageUrls}
      alt={{ en: 'Persistent storage architecture', 'zh-CN': '持久化存储链路架构图' }}
      width={800}
      height={540}
      className={className}
    />
  )
}

export function PublicPreviewSequenceDiagram() {
  const { isDark } = useSiteContext()
  const [flow, setFlow] = useState<keyof typeof previewFlows>('docker')

  return (
    <div className="mt-6">
      <div className="mb-3 flex gap-1">
        {(['docker', 'e2b'] as const).map((key) => (
          <button
            key={key}
            type="button"
            onClick={() => setFlow(key)}
            className={`rounded px-3 py-1.5 text-sm font-medium transition-colors duration-300 ${
              flow === key
                ? isDark ? 'bg-neutral-800 text-white' : 'bg-neutral-100 text-neutral-950'
                : isDark ? 'text-neutral-400 hover:text-white' : 'text-neutral-500 hover:text-neutral-950'
            }`}
          >
            {previewFlows[key].label}
          </button>
        ))}
      </div>
      <ThemedDiagram
        urls={previewFlows[flow].urls}
        alt={{ en: 'Public preview subdomain proxy request sequence', 'zh-CN': '公开预览子域名代理请求时序图' }}
        width={1100}
        height={580}
      />
    </div>
  )
}
