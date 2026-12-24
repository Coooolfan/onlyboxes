import { getDocEntry, getDocHref, getDocsRootHref, getOtherDocsLocale, type DocsLocale } from '../features/docs/registry'
import { defaultDocsLocale, getLegacyRedirect, normalizePathname } from './routing'

const SITE_URL = 'https://onlybox.es'

interface AlternateLink {
  href: string
  hrefLang: string
}

export interface PageSeoData {
  alternates: AlternateLink[]
  canonical: string
  description: string
  lang: string
  robots?: string
  title: string
}

function toAbsoluteUrl(pathname: string) {
  return new URL(pathname, SITE_URL).toString()
}

function buildDocsAlternates(locale: DocsLocale, slug: string) {
  const currentPath = getDocHref(locale, slug)
  const otherLocale = getOtherDocsLocale(locale)
  const defaultHref = slug === ''
    ? '/docs/'
    : getDocEntry(defaultDocsLocale, slug)
      ? getDocHref(defaultDocsLocale, slug)
      : currentPath
  const links: AlternateLink[] = [{ href: toAbsoluteUrl(currentPath), hrefLang: locale }]

  if (getDocEntry(otherLocale, slug)) {
    links.push({ href: toAbsoluteUrl(getDocHref(otherLocale, slug)), hrefLang: otherLocale })
  }

  links.push({ href: toAbsoluteUrl(defaultHref), hrefLang: 'x-default' })
  return links
}

function notFoundSeo(pathname = '/404'): PageSeoData {
  return {
    alternates: [],
    canonical: toAbsoluteUrl(pathname),
    description: 'The requested page does not exist on the OnlyBoxes website.',
    lang: defaultDocsLocale,
    robots: 'noindex',
    title: '404 | OnlyBoxes',
  }
}

export function getSeoForPath(pathname: string): PageSeoData {
  const normalizedPathname = normalizePathname(pathname)

  if (normalizedPathname === '/') {
    return {
      alternates: [],
      canonical: toAbsoluteUrl('/'),
      description: 'OnlyBoxes is a self-hosted code execution sandbox platform for individuals and small teams.',
      lang: defaultDocsLocale,
      title: 'OnlyBoxes - Self-hosted Code Execution Sandbox Platform',
    }
  }

  const redirect = getLegacyRedirect(normalizedPathname)
  if (redirect) {
    return {
      alternates: [],
      canonical: toAbsoluteUrl(redirect.to),
      description: redirect.locale === 'zh-CN'
        ? '文档页面已迁移，正在跳转到最新地址。'
        : 'The documentation page has moved and is redirecting to the latest location.',
      lang: redirect.locale,
      robots: 'noindex',
      title: 'Redirecting | OnlyBoxes Docs',
    }
  }

  if (normalizedPathname === '/docs') {
    return {
      alternates: [
        { href: toAbsoluteUrl(getDocsRootHref('en')), hrefLang: 'en' },
        { href: toAbsoluteUrl(getDocsRootHref('zh-CN')), hrefLang: 'zh-CN' },
        { href: toAbsoluteUrl('/docs/'), hrefLang: 'x-default' },
      ],
      canonical: toAbsoluteUrl('/docs/'),
      description: 'Choose a documentation language to browse the static OnlyBoxes docs site.',
      lang: defaultDocsLocale,
      title: 'OnlyBoxes Docs',
    }
  }

  const docsMatch = normalizedPathname.match(/^\/(en|zh-CN)\/docs(?:\/(.*))?$/)
  if (docsMatch) {
    const locale = docsMatch[1] as DocsLocale
    const entry = getDocEntry(locale, docsMatch[2] ?? '')
    if (entry === null) {
      return notFoundSeo('/404')
    }

    return {
      alternates: buildDocsAlternates(locale, entry.meta.slug),
      canonical: toAbsoluteUrl(getDocHref(locale, entry.meta.slug)),
      description: entry.meta.description,
      lang: locale,
      title: `${entry.meta.title} | OnlyBoxes Docs`,
    }
  }

  return notFoundSeo(normalizedPathname === '/404' ? '/404' : normalizedPathname)
}

function upsertHeadTag<K extends 'meta' | 'link'>(
  tag: K,
  seoKey: string,
  attrName: string,
  attrValue: string,
  valueAttr: string,
  value: string,
) {
  let element = document.head.querySelector<HTMLElementTagNameMap[K]>(`${tag}[data-ob-seo="${seoKey}"]`)
    ?? document.head.querySelector<HTMLElementTagNameMap[K]>(`${tag}[${attrName}="${attrValue}"]`)

  if (element === null) {
    element = document.createElement(tag)
    element.setAttribute(attrName, attrValue)
    document.head.append(element)
  }

  element.setAttribute('data-ob-seo', seoKey)
  element.setAttribute(valueAttr, value)
}

export function applySeoToDocument(seo: PageSeoData) {
  document.title = seo.title
  document.documentElement.lang = seo.lang
  upsertHeadTag('meta', 'description', 'name', 'description', 'content', seo.description)
  upsertHeadTag('link', 'canonical', 'rel', 'canonical', 'href', seo.canonical)

  if (seo.robots) {
    upsertHeadTag('meta', 'robots', 'name', 'robots', 'content', seo.robots)
  } else {
    document.head.querySelector('meta[data-ob-seo="robots"]')?.remove()
  }

  for (const element of document.head.querySelectorAll('link[data-ob-seo="alternate"]')) {
    element.remove()
  }

  for (const alternate of seo.alternates) {
    const element = document.createElement('link')
    element.setAttribute('data-ob-seo', 'alternate')
    element.setAttribute('rel', 'alternate')
    element.setAttribute('hreflang', alternate.hrefLang)
    element.setAttribute('href', alternate.href)
    document.head.append(element)
  }
}
