import fs from 'node:fs'
import path from 'node:path'
import { pathToFileURL } from 'node:url'

const rootDir = path.resolve(import.meta.dirname, '..')
const distDir = path.join(rootDir, 'dist')
const template = fs.readFileSync(path.join(distDir, 'index.html'), 'utf8')
const serverEntry = await import(pathToFileURL(path.join(distDir, 'server', 'entry-server.js')).href)

function escapeMarkup(value) {
  return String(value)
    .replaceAll('&', '&amp;')
    .replaceAll('<', '&lt;')
    .replaceAll('>', '&gt;')
    .replaceAll('"', '&quot;')
    .replaceAll("'", '&apos;')
}

function renderSeoHead(seo) {
  return [
    `<title>${escapeMarkup(seo.title)}</title>`,
    `<meta data-ob-seo="description" name="description" content="${escapeMarkup(seo.description)}">`,
    `<link data-ob-seo="canonical" rel="canonical" href="${escapeMarkup(seo.canonical)}">`,
    seo.robots ? `<meta data-ob-seo="robots" name="robots" content="${escapeMarkup(seo.robots)}">` : '',
    ...seo.alternates.map(
      (alt) => `<link data-ob-seo="alternate" rel="alternate" hreflang="${escapeMarkup(alt.hrefLang)}" href="${escapeMarkup(alt.href)}">`,
    ),
  ].filter(Boolean).join('\n    ')
}

function replaceRequired(source, pattern, replacement, label) {
  let matched = false
  const result = source.replace(pattern, () => {
    matched = true
    return replacement
  })
  if (!matched) {
    throw new Error(`Prerender template is missing required placeholder: ${label}`)
  }
  return result
}

function renderDocument({ appHtml, seo }) {
  let html = replaceRequired(
    template,
    /<html lang="[^"]*">/,
    `<html lang="${escapeMarkup(seo.lang)}">`,
    '<html lang="...">',
  )
  html = replaceRequired(
    html,
    /<title>[\s\S]*?<\/title>/,
    renderSeoHead(seo),
    '<title>...</title>',
  )
  html = replaceRequired(
    html,
    '<div id="root"></div>',
    `<div id="root">${appHtml}</div>`,
    '<div id="root"></div>',
  )
  return html
}

function renderRedirectDocument(page) {
  return `<!doctype html>
<html lang="${escapeMarkup(page.seo.lang)}">
  <head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>${escapeMarkup(page.seo.title)}</title>
    <meta data-ob-seo="description" name="description" content="${escapeMarkup(page.seo.description)}">
    <meta data-ob-seo="robots" name="robots" content="${escapeMarkup(page.seo.robots ?? 'noindex')}">
    <link data-ob-seo="canonical" rel="canonical" href="${escapeMarkup(page.seo.canonical)}">
    <meta http-equiv="refresh" content="0; url=${escapeMarkup(page.redirectTo)}">
    <script>window.location.replace(${JSON.stringify(page.redirectTo)})</script>
  </head>
  <body>
    <p>Redirecting to <a href="${escapeMarkup(page.redirectTo)}">${escapeMarkup(page.redirectTo)}</a>...</p>
  </body>
</html>
`
}

function resolveOutputFile(pathname) {
  if (pathname === '/') {
    return path.join(distDir, 'index.html')
  }

  if (pathname === '/404') {
    return path.join(distDir, '404.html')
  }

  return path.join(distDir, pathname.replace(/^\//, ''), 'index.html')
}

function writeHtmlFile(targetFile, html) {
  fs.mkdirSync(path.dirname(targetFile), { recursive: true })
  fs.writeFileSync(targetFile, html)
}

const pages = serverEntry.getPrerenderPages()
const sitemapEntries = []

for (const page of pages) {
  const outputFile = resolveOutputFile(page.pathname)

  if (page.kind === 'redirect') {
    writeHtmlFile(outputFile, renderRedirectDocument(page))
    continue
  }

  const renderedPage = serverEntry.renderPage(page.pathname)
  writeHtmlFile(outputFile, renderDocument(renderedPage))

  if (page.pathname !== '/404' && !renderedPage.seo.robots?.includes('noindex')) {
    sitemapEntries.push([
      '  <url>',
      `    <loc>${escapeMarkup(renderedPage.seo.canonical)}</loc>`,
      ...renderedPage.seo.alternates.map((alt) => `    <xhtml:link rel="alternate" hreflang="${escapeMarkup(alt.hrefLang)}" href="${escapeMarkup(alt.href)}"/>`),
      '  </url>',
    ].join('\n'))
  }
}

fs.writeFileSync(
  path.join(distDir, 'sitemap.xml'),
  [
    '<?xml version="1.0" encoding="UTF-8"?>',
    '<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"',
    '        xmlns:xhtml="http://www.w3.org/1999/xhtml">',
    ...sitemapEntries,
    '</urlset>',
  ].join('\n'),
)

fs.rmSync(path.join(distDir, 'server'), { recursive: true, force: true })
