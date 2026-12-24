import { useEffect, useState } from 'react'
import { CopyButton } from '../site/CopyButton'
import { useSiteContext } from '../site/SiteContext'

interface GitHubTag {
  name: string
}

const REPO = 'Coooolfan/onlyboxes'
const DEFAULT_TAG =
  (typeof import.meta.env.VITE_DEFAULT_TAG === 'string' ? import.meta.env.VITE_DEFAULT_TAG.trim() : '') || 'latest'

const copy = {
  en: { label: 'Version', loading: 'loading…', failed: 'failed to load', copy: 'Copy', releases: 'Browse all releases' },
  'zh-CN': { label: '版本', loading: '加载中…', failed: '加载失败', copy: '复制', releases: '查看全部发行版' },
} as const

function buildCommand(tag: string) {
  return !tag || tag === 'latest'
    ? 'curl -fsSL https://onlybox.es/install.sh | bash'
    : `curl -fsSL https://onlybox.es/install.sh | bash -s -- --tag ${tag}`
}

export function TagSelector() {
  const { locale } = useSiteContext()
  const t = copy[locale]
  const [tags, setTags] = useState<string[] | null>(null)
  const [loadFailed, setLoadFailed] = useState(false)
  const [selected, setSelected] = useState(DEFAULT_TAG)

  useEffect(() => {
    let cancelled = false
    fetch(`https://api.github.com/repos/${REPO}/tags?per_page=20`, {
      headers: { Accept: 'application/vnd.github+json' },
    })
      .then((res) => {
        if (!res.ok) throw new Error(`HTTP ${res.status}`)
        return res.json() as Promise<GitHubTag[]>
      })
      .then((data) => {
        if (cancelled) return
        const names = data.map((tag) => tag.name)
        setTags(names)
        if (names.length > 0 && !names.includes(DEFAULT_TAG)) {
          setSelected(names[0])
        }
      })
      .catch(() => {
        if (!cancelled) setLoadFailed(true)
      })
    return () => {
      cancelled = true
    }
  }, [])

  const command = buildCommand(selected)
  const options = tags ?? [DEFAULT_TAG]

  return (
    <div className="mt-6">
      <div className="mb-2 flex items-center gap-2 text-xs text-(--ob-muted)">
        <label htmlFor="tag-selector-version" className="font-medium">
          {t.label}
        </label>
        <select
          id="tag-selector-version"
          value={selected}
          onChange={(event) => setSelected(event.target.value)}
          className="rounded border border-(--ob-line) bg-(--ob-bg) px-2 py-1 font-mono text-xs text-(--ob-ink) focus:outline-none focus:ring-1 focus:ring-(--ob-ink)"
        >
          {options.map((name) => (
            <option key={name} value={name}>
              {name}
            </option>
          ))}
        </select>
        <span className="text-(--ob-muted)">
          {tags === null && !loadFailed ? t.loading : null}
          {loadFailed ? (
            <a
              href={`https://github.com/${REPO}/releases`}
              target="_blank"
              rel="noreferrer"
              className="underline decoration-(--ob-line) underline-offset-4 hover:decoration-(--ob-ink)"
            >
              {t.failed} — {t.releases}
            </a>
          ) : null}
        </span>
      </div>
      <div className="group relative">
        <pre className="overflow-x-auto rounded border border-(--ob-line) bg-(--ob-pre-bg) px-5 py-4 text-sm leading-7 text-(--ob-pre-text)">
          <code>{command}</code>
        </pre>
        <CopyButton
          getText={() => command}
          ariaLabel={t.copy}
          className="absolute top-2.5 right-2.5 rounded bg-(--ob-pre-bg) p-1.5 text-(--ob-pre-text) opacity-0 transition-opacity group-hover:opacity-70"
        />
      </div>
    </div>
  )
}
