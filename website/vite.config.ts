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
