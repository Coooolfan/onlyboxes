import { useState } from 'react'
import type { DocsLocale } from '../docs/registry'
import { useSiteContext } from './SiteContext'

type ThemedUrls = Record<DocsLocale, { light: string; dark: string }>

const diagramAssets = import.meta.glob<string>(
  '../../../../static/{architecture,persistent-storage-arch,public-preview-seq-}*.svg',
  { eager: true, query: '?url', import: 'default' },
)

function themedUrls(base: string): ThemedUrls {
  const url = (suffix: string) => {
    const asset = diagramAssets[`../../../../static/${base}${suffix}.svg`]
    if (!asset) throw new Error(`Missing diagram asset: ${base}${suffix}.svg`)
    return asset
  }
  return {
    en: { light: url(''), dark: url('-dark') },
    'zh-CN': { light: url('.zh-CN'), dark: url('.zh-CN-dark') },
  }
}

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

const architectureUrls = themedUrls('architecture')
const storageUrls = themedUrls('persistent-storage-arch')

const previewFlows = {
  docker: { label: 'Docker / Boxlite', urls: themedUrls('public-preview-seq-docker') },
  e2b: { label: 'E2B', urls: themedUrls('public-preview-seq-e2b') },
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
