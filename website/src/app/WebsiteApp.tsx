import { useEffect } from 'react'
import { useLocation } from 'react-router-dom'
import { SiteProvider } from '../features/site/SiteContext'
import { WebsiteRoutes } from './routes'
import { applySeoToDocument, getSeoForPath } from './seo'

export function WebsiteApp() {
  const { pathname } = useLocation()

  useEffect(() => {
    applySeoToDocument(getSeoForPath(pathname))
  }, [pathname])

  return (
    <SiteProvider pathname={pathname}>
      <WebsiteRoutes />
    </SiteProvider>
  )
}
