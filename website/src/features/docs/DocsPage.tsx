import { useEffect, useRef, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { Github, Languages, List, Moon, Sun, X } from 'lucide-react'
import {
  type DocsLocale,
  docsLocaleLabels,
  getAlternateDocHref,
  getDocEntry,
  getDocHref,
  listLocaleSections,
} from './registry'
import { mdxComponents } from './mdx-components'
import { useSiteContext } from '../site/SiteContext'
import { CommunityMenu } from '../site/CommunityMenu'

interface TocItem {
  id: string
  title: string
  level: 2 | 3 | 4
}

interface TocHighlight {
  top: number
  height: number
  visible: boolean
}

const docsCopy = {
  en: {
    docs: 'Docs',
    menu: 'Menu',
    onThisPage: 'On this page',
    github: 'GitHub',
  },
  'zh-CN': {
    docs: '文档',
    menu: '目录',
    onThisPage: '本页内容',
    github: 'GitHub',
  },
} as const

function useTableOfContents(key: string) {
  const [items, setItems] = useState<TocItem[]>([])

  useEffect(() => {
    const frame = window.requestAnimationFrame(() => {
      const container = document.getElementById('docs-content')

      if (!container) {
        setItems([])
        return
      }

      const headings = [...container.querySelectorAll<HTMLHeadingElement>('h2[id], h3[id], h4[id]')].map((heading) => {
        const level: TocItem['level'] = heading.tagName === 'H2' ? 2 : heading.tagName === 'H3' ? 3 : 4

        return {
          id: heading.id,
          title: heading.textContent?.trim() ?? '',
          level,
        }
      })

      setItems(headings.filter((heading) => heading.title))
    })

    return () => window.cancelAnimationFrame(frame)
  }, [key])

  return items
}

function areSameIds(left: string[], right: string[]) {
  if (left.length !== right.length) {
    return false
  }

  return left.every((value, index) => value === right[index])
}

function useVisibleTocItems(items: TocItem[], key: string) {
  const [activeIds, setActiveIds] = useState<string[]>([])

  useEffect(() => {
    if (!items.length) {
      setActiveIds((current) => (current.length ? [] : current))
      return
    }

    let frame = 0

    const updateVisibleSections = () => {
      const container = document.getElementById('docs-content')

      if (!container) {
        setActiveIds((current) => (current.length ? [] : current))
        return
      }

      const headings = items
        .map((item) => document.getElementById(item.id))
        .filter((heading): heading is HTMLElement => heading instanceof HTMLElement)

      if (!headings.length) {
        setActiveIds((current) => (current.length ? [] : current))
        return
      }

      const viewportTop = window.scrollY + 104
      const viewportBottom = window.scrollY + window.innerHeight - 32
      const contentBottom = container.getBoundingClientRect().bottom + window.scrollY
      const nextActiveIds = headings.flatMap((heading, index) => {
        const sectionTop = heading.getBoundingClientRect().top + window.scrollY
        const nextHeading = headings[index + 1]
        const sectionBottom = nextHeading
          ? nextHeading.getBoundingClientRect().top + window.scrollY
          : contentBottom

        return sectionBottom > viewportTop && sectionTop < viewportBottom ? [heading.id] : []
      })

      setActiveIds((current) => (areSameIds(current, nextActiveIds) ? current : nextActiveIds))
    }

    const scheduleUpdate = () => {
      window.cancelAnimationFrame(frame)
      frame = window.requestAnimationFrame(updateVisibleSections)
    }

    scheduleUpdate()
    window.addEventListener('scroll', scheduleUpdate, { passive: true })
    window.addEventListener('resize', scheduleUpdate)

    return () => {
      window.cancelAnimationFrame(frame)
      window.removeEventListener('scroll', scheduleUpdate)
      window.removeEventListener('resize', scheduleUpdate)
    }
  }, [items, key])

  return activeIds
}

function DocsNavigation({
  locale,
  currentSlug,
  isDark,
  onNavigate,
}: {
  locale: DocsLocale
  currentSlug: string
  isDark: boolean
  onNavigate?: () => void
}) {
  const copy = docsCopy[locale]
  const sections = listLocaleSections(locale)

  return (
    <nav aria-label={copy.docs} className="space-y-6">
      {sections.map((section) => (
        <div key={section.title}>
          <p
            className={`mb-2 text-xs font-semibold tracking-[0.18em] uppercase transition-colors duration-300 ${
              isDark ? 'text-neutral-500' : 'text-neutral-400'
            }`}
          >
            {section.title}
          </p>
          <ul className="space-y-0.5">
            {section.docs.map((doc) => {
              const active = doc.meta.slug === currentSlug
              return (
                <li key={doc.meta.slug || '__root__'}>
                  <Link
                    to={getDocHref(locale, doc.meta.slug)}
                    onClick={onNavigate}
                    className={`block rounded-sm px-2.5 py-1.5 text-sm transition-colors duration-300 ${
                      active
                        ? isDark
                          ? 'bg-neutral-800 text-white'
                          : 'bg-neutral-100 text-neutral-950'
                        : isDark
                          ? 'text-neutral-400 hover:text-white'
                          : 'text-neutral-600 hover:text-neutral-950'
                    }`}
                  >
                    {doc.meta.title}
                  </Link>
                </li>
              )
            })}
          </ul>
        </div>
      ))}
    </nav>
  )
}

function DocsTableOfContents({
  locale,
  items,
  activeIds,
  isDark,
}: {
  locale: DocsLocale
  items: TocItem[]
  activeIds: string[]
  isDark: boolean
}) {
  const copy = docsCopy[locale]
  const listRef = useRef<HTMLUListElement | null>(null)
  const itemRefs = useRef<Record<string, HTMLAnchorElement | null>>({})
  const [highlight, setHighlight] = useState<TocHighlight>({ top: 0, height: 0, visible: false })

  useEffect(() => {
    const updateHighlight = () => {
      const list = listRef.current

      if (!list || !activeIds.length) {
        setHighlight((current) => (current.visible ? { top: 0, height: 0, visible: false } : current))
        return
      }

      const activeLinks = activeIds
        .map((id) => itemRefs.current[id])
        .filter((link): link is HTMLAnchorElement => link instanceof HTMLAnchorElement)

      if (!activeLinks.length) {
        setHighlight((current) => (current.visible ? { top: 0, height: 0, visible: false } : current))
        return
      }

      const listRect = list.getBoundingClientRect()
      const firstRect = activeLinks[0].getBoundingClientRect()
      const lastRect = activeLinks[activeLinks.length - 1].getBoundingClientRect()
      const nextHighlight = {
        top: firstRect.top - listRect.top,
        height: lastRect.bottom - firstRect.top,
        visible: true,
      }

      setHighlight((current) =>
        current.top === nextHighlight.top &&
        current.height === nextHighlight.height &&
        current.visible === nextHighlight.visible
          ? current
          : nextHighlight,
      )
    }

    updateHighlight()
    window.addEventListener('resize', updateHighlight)

    return () => {
      window.removeEventListener('resize', updateHighlight)
    }
  }, [activeIds, items])

  if (!items.length) {
    return null
  }

  return (
    <div>
      <p
        className={`mb-3 text-xs font-semibold tracking-[0.18em] uppercase transition-colors duration-300 ${
          isDark ? 'text-neutral-500' : 'text-neutral-400'
        }`}
      >
        {copy.onThisPage}
      </p>
      <div className="relative">
        <div
          aria-hidden="true"
          className={`pointer-events-none absolute inset-x-0 rounded-md transition-[transform,height,opacity] duration-300 ease-out ${
            isDark ? 'bg-neutral-900/80' : 'bg-neutral-100'
          }`}
          style={{
            height: `${highlight.height}px`,
            opacity: highlight.visible ? 1 : 0,
            transform: `translateY(${highlight.top}px)`,
          }}
        />
        <ul ref={listRef} className="relative space-y-1.5">
          {items.map((item) => {
            const active = activeIds.includes(item.id)

            return (
              <li key={item.id}>
                <a
                  href={`#${item.id}`}
                  ref={(node) => {
                    itemRefs.current[item.id] = node
                  }}
                  data-active={active ? 'true' : 'false'}
                  className={`relative z-10 block rounded-md px-2.5 py-1.5 text-sm transition-colors duration-300 ${
                    active
                      ? isDark
                        ? 'text-white'
                        : 'text-neutral-950'
                      : isDark
                        ? 'text-neutral-500 hover:text-white'
                        : 'text-neutral-500 hover:text-neutral-950'
                  } ${item.level === 3 ? 'pl-5' : ''} ${item.level === 4 ? 'pl-8' : ''}`}
                >
                  {item.title}
                </a>
              </li>
            )
          })}
        </ul>
      </div>
    </div>
  )
}

export function DocsPage({ locale }: { locale: DocsLocale }) {
  const params = useParams()
  const currentSlug = (params['*'] ?? '').replace(/^\/+|\/+$/g, '')
  const entry = getDocEntry(locale, currentSlug)
  const copy = docsCopy[locale]
  const [isMenuOpen, setIsMenuOpen] = useState(false)
  const tocItems = useTableOfContents(`${locale}:${currentSlug}:${entry?.meta.title ?? '404'}`)
  const activeTocItems = useVisibleTocItems(tocItems, `${locale}:${currentSlug}:${entry?.meta.title ?? '404'}`)
  const targetLocale = locale === 'en' ? 'zh-CN' : 'en'

  const { isDark, setIsDark, setLocale: setSiteLocale } = useSiteContext()

  useEffect(() => {
    setSiteLocale(locale)
  }, [locale, setSiteLocale])

  useEffect(() => {
    setIsMenuOpen(false)
  }, [locale, currentSlug])

  useEffect(() => {
    if (!entry) return
    const { hash } = window.location
    if (!hash) return
    const frame = requestAnimationFrame(() => {
      const el = document.getElementById(decodeURIComponent(hash.slice(1)))
      el?.scrollIntoView()
    })
    return () => cancelAnimationFrame(frame)
  }, [entry])

  if (!entry) {
    return null
  }

  const alternateHref = getAlternateDocHref(locale, entry.meta.slug)
  const CurrentDoc = entry.Component

  const headerBtnClass = `items-center gap-2 rounded px-3 py-2 text-sm font-medium transition-colors duration-300 ${
    isDark
      ? 'text-neutral-400 hover:text-white'
      : 'text-neutral-500 hover:text-black'
  }`

  return (
    <div
      data-docs-theme={isDark ? 'dark' : 'light'}
      className={`min-h-screen transition-colors duration-300 ${
        isDark ? 'bg-neutral-950 text-white selection:bg-neutral-800' : 'bg-white text-black selection:bg-neutral-200'
      }`}
    >
      <header
        className={`sticky top-0 z-40 border-b backdrop-blur-sm transition-colors duration-300 ${
          isDark ? 'border-neutral-900 bg-neutral-950/90' : 'border-neutral-100 bg-white/90'
        }`}
      >
        <div className="mx-auto flex max-w-7xl items-center justify-between gap-4 px-4 py-4 sm:px-6 lg:px-8">
          <div className="flex items-center gap-4">
            <Link
              to="/"
              className={`flex items-center gap-2 text-sm font-semibold tracking-tight transition-colors duration-300 ${
                isDark ? 'text-white' : 'text-black'
              }`}
            >
              <img src="/favicon.png" alt="OnlyBoxes" className="h-5 w-5 rounded" />
              <span>OnlyBoxes</span>
            </Link>
            <div
              className={`hidden h-5 w-px transition-colors duration-300 md:block ${
                isDark ? 'bg-neutral-800' : 'bg-neutral-200'
              }`}
            />
            <span
              className={`hidden text-sm transition-colors duration-300 md:block ${
                isDark ? 'text-neutral-500' : 'text-neutral-500'
              }`}
            >
              {copy.docs}
            </span>
          </div>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={() => setIsDark((v) => !v)}
              className={`rounded p-2 transition-colors duration-300 ${
                isDark ? 'text-neutral-400 hover:text-white' : 'text-neutral-500 hover:text-black'
              }`}
              aria-label="Toggle theme"
            >
              {isDark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <Link
              to={alternateHref}
              aria-label={docsLocaleLabels[targetLocale]}
              className={`inline-flex ${headerBtnClass}`}
            >
              <Languages className="h-4 w-4" />
              <span className="hidden sm:inline">{docsLocaleLabels[targetLocale]}</span>
            </Link>
            <CommunityMenu isDark={isDark} locale={locale} />
            <a
              href="https://github.com/Coooolfan/onlyboxes"
              target="_blank"
              rel="noreferrer"
              className={`hidden sm:inline-flex ${headerBtnClass}`}
            >
              <Github className="h-4 w-4" />
              {copy.github}
            </a>
            <button
              type="button"
              onClick={() => setIsMenuOpen(true)}
              aria-label={copy.menu}
              className={`inline-flex lg:hidden ${headerBtnClass}`}
            >
              <List className="h-4 w-4" />
              <span className="hidden sm:inline">{copy.menu}</span>
            </button>
          </div>
        </div>
      </header>

      <div className="mx-auto flex max-w-7xl gap-8 px-4 py-8 sm:px-6 lg:px-8">
        <aside className="docs-scrollbar sticky top-24 hidden h-[calc(100vh-7rem)] w-56 shrink-0 overflow-y-auto pr-4 lg:block">
          <DocsNavigation locale={locale} currentSlug={entry?.meta.slug ?? currentSlug} isDark={isDark} />
        </aside>

        <main
          className={`min-w-0 flex-1 border-l pl-8 transition-colors duration-300 ${
            isDark ? 'border-neutral-800' : 'border-neutral-200'
          }`}
        >
          <div className="px-2 py-2 sm:px-4">
            <article id="docs-content">
              <CurrentDoc components={mdxComponents} />
            </article>
          </div>

        </main>

        <aside
          className={`docs-scrollbar sticky top-24 hidden h-[calc(100vh-7rem)] w-52 shrink-0 overflow-y-auto border-l pl-6 transition-colors duration-300 xl:block ${
            isDark ? 'border-neutral-800' : 'border-neutral-200'
          }`}
        >
          <DocsTableOfContents locale={locale} items={tocItems} activeIds={activeTocItems} isDark={isDark} />
        </aside>
      </div>

      {isMenuOpen ? (
        <div className="fixed inset-0 z-50 bg-neutral-950/50 backdrop-blur-sm lg:hidden">
          <div
            className={`ml-auto h-full w-full max-w-sm p-6 shadow-2xl transition-colors duration-300 ${
              isDark ? 'bg-neutral-950' : 'bg-white'
            }`}
          >
            <div className="mb-6 flex items-center justify-between">
              <p
                className={`text-sm font-semibold tracking-[0.18em] uppercase transition-colors duration-300 ${
                  isDark ? 'text-neutral-500' : 'text-neutral-400'
                }`}
              >
                {copy.menu}
              </p>
              <button
                type="button"
                onClick={() => setIsMenuOpen(false)}
                className={`rounded p-2 transition-colors duration-300 ${
                  isDark
                    ? 'text-neutral-400 hover:text-white'
                    : 'text-neutral-500 hover:text-black'
                }`}
                aria-label="Close menu"
              >
                <X className="h-4 w-4" />
              </button>
            </div>
            <DocsNavigation
              locale={locale}
              currentSlug={entry?.meta.slug ?? currentSlug}
              isDark={isDark}
              onNavigate={() => setIsMenuOpen(false)}
            />
          </div>
        </div>
      ) : null}
    </div>
  )
}
