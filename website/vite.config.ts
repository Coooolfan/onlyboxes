import { defineConfig } from 'vitest/config'
import type { Plugin } from 'vite'
import react from '@vitejs/plugin-react'
import mdx from '@mdx-js/rollup'
import tailwindcss from '@tailwindcss/vite'
import remarkGfm from 'remark-gfm'
import rehypeSlug from 'rehype-slug'
import rehypeShiki from '@shikijs/rehype'
import fs from 'node:fs'
import path from 'node:path'

const mdxPlugin = mdx({
  remarkPlugins: [remarkGfm],
  rehypePlugins: [
    rehypeSlug,
    [
      rehypeShiki,
      {
        themes: {
          light: 'github-light',
          dark: 'github-dark',
        },
        defaultColor: false,
        defaultLanguage: 'text',
        fallbackLanguage: 'text',
        langAlias: {
          env: 'dotenv',
        },
      },
    ],
  ],
}) as Plugin

mdxPlugin.enforce = 'pre'

const SHARED_PUBLIC_ASSETS: ReadonlyArray<{
  publicPath: string
  sourcePath: string
}> = [
  { publicPath: 'install.py', sourcePath: '../scripts/install.py' },
  { publicPath: 'install.sh', sourcePath: '../scripts/install.sh' },
  { publicPath: 'docs-assets/claude-code-demo.jpg', sourcePath: '../static/claude-code-demo.jpg' },
  { publicPath: 'docs-assets/quickstart-login.png', sourcePath: '../static/docs/quickstart-login.png' },
  {
    publicPath: 'docs-assets/quickstart-token-modal.png',
    sourcePath: '../static/docs/quickstart-token-modal.png',
  },
  {
    publicPath: 'docs-assets/quickstart-worker-created-modal.jpg',
    sourcePath: '../static/docs/quickstart-worker-created-modal.jpg',
  },
  {
    publicPath: 'docs-assets/quickstart-worker-startup-tool.jpg',
    sourcePath: '../static/docs/quickstart-worker-startup-tool.jpg',
  },
  {
    publicPath: 'docs-assets/quickstart-workers-page.png',
    sourcePath: '../static/docs/quickstart-workers-page.png',
  },
]

function syncSharedPublicAssetsPlugin(): Plugin {
  let rootDir = import.meta.dirname
  let publicDir = path.resolve(import.meta.dirname, 'public')
  let enabled = true

  function syncAssets() {
    if (!enabled) {
      return
    }
    for (const asset of SHARED_PUBLIC_ASSETS) {
      const sourceFile = path.resolve(rootDir, asset.sourcePath)
      if (!fs.existsSync(sourceFile) || !fs.statSync(sourceFile).isFile()) {
        throw new Error(`Missing shared public asset source: ${sourceFile}`)
      }
      const targetFile = path.join(publicDir, ...asset.publicPath.split('/'))
      fs.mkdirSync(path.dirname(targetFile), { recursive: true })
      fs.copyFileSync(sourceFile, targetFile)
    }
  }

  return {
    name: 'sync-shared-public-assets',
    configResolved(config) {
      rootDir = config.root
      publicDir = config.publicDir || path.resolve(config.root, 'public')
      enabled = !config.build.ssr && config.mode !== 'test'
    },
    buildStart() {
      syncAssets()
    },
  }
}

function previewDirectoryRedirectPlugin(): Plugin {
  let outDir = path.resolve(import.meta.dirname, 'dist')

  return {
    name: 'preview-directory-redirect',
    configResolved(config) {
      outDir = path.resolve(config.root, config.build.outDir)
    },
    configurePreviewServer(server) {
      server.middlewares.use((req, res, next) => {
        if (!req.url || (req.method !== 'GET' && req.method !== 'HEAD')) {
          next()
          return
        }

        const requestUrl = new URL(req.url, 'http://localhost')
        const pathname = requestUrl.pathname

        if (pathname === '/' || pathname.endsWith('/') || path.extname(pathname)) {
          next()
          return
        }

        const targetIndex = path.join(outDir, pathname.replace(/^\//, ''), 'index.html')

        if (!fs.existsSync(targetIndex)) {
          next()
          return
        }

        res.statusCode = 308
        res.setHeader('Location', `${pathname}/${requestUrl.search}`)
        res.end()
      })
    },
  }
}

// https://vite.dev/config/
export default defineConfig({
  build: {
    manifest: true,
  },
  plugins: [
    mdxPlugin,
    syncSharedPublicAssetsPlugin(),
    previewDirectoryRedirectPlugin(),
    react({
      include: /\.(mdx|js|jsx|ts|tsx)$/,
    }),
    tailwindcss(),
  ],
  test: {
    environment: 'jsdom',
    globals: true,
    setupFiles: './src/test/setup.ts',
  },
})
