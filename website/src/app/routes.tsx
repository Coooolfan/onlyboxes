import { Navigate, Route, Routes, useParams } from 'react-router-dom'
import HomePage from '../pages/HomePage'
import SiteNotFoundPage from '../pages/SiteNotFoundPage'
import DocsIndexPage from '../pages/DocsIndexPage'
import { DocsPage } from '../features/docs/DocsPage'
import { getDocEntry, isDocsLocale } from '../features/docs/registry'
import { docsLegacyRedirects } from './routing'

function LocaleDocsPage() {
  const { locale, '*': slug = '' } = useParams()

  if (!locale || !isDocsLocale(locale)) {
    return <SiteNotFoundPage />
  }

  const entry = getDocEntry(locale, slug)
  if (entry === null) {
    return <Navigate replace to="/404" />
  }

  return <DocsPage entry={entry} />
}

export function WebsiteRoutes() {
  return (
    <Routes>
      <Route path="/" element={<HomePage />} />
      <Route path="/docs" element={<DocsIndexPage />} />
      {docsLegacyRedirects.map((redirect) => (
        <Route key={redirect.from} path={redirect.from} element={<Navigate replace to={redirect.to} />} />
      ))}
      <Route path="/:locale/docs" element={<LocaleDocsPage />} />
      <Route path="/:locale/docs/*" element={<LocaleDocsPage />} />
      <Route path="/404" element={<SiteNotFoundPage />} />
      <Route path="*" element={<SiteNotFoundPage />} />
    </Routes>
  )
}
