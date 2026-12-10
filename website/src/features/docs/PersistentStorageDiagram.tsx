import archDarkUrl from '../../../../static/persistent-storage-arch-dark.svg?url'
import archUrl from '../../../../static/persistent-storage-arch.svg?url'
import archZhCnDarkUrl from '../../../../static/persistent-storage-arch.zh-CN-dark.svg?url'
import archZhCnUrl from '../../../../static/persistent-storage-arch.zh-CN.svg?url'
import { useSiteContext } from '../site/SiteContext'

interface PersistentStorageDiagramProps {
  className?: string
}

const diagramUrls = {
  en: {
    light: archUrl,
    dark: archDarkUrl,
  },
  'zh-CN': {
    light: archZhCnUrl,
    dark: archZhCnDarkUrl,
  },
} as const

export function PersistentStorageDiagram({ className = '' }: PersistentStorageDiagramProps) {
  const { isDark, locale } = useSiteContext()
  const src = diagramUrls[locale][isDark ? 'dark' : 'light']
  const alt = locale === 'zh-CN' ? '持久化存储链路架构图' : 'Persistent storage architecture'

  return (
    <img
      src={src}
      alt={alt}
      width={800}
      height={540}
      loading="lazy"
      className={`block h-auto w-full ${className}`.trim()}
    />
  )
}
