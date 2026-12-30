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

const SHARED_PUBLIC_ASSETS: ReadonlyArray<readonly [publicPath: string, sourcePath: string]> = [
  ['install.py', '../scripts/install.py'],
  ['install.sh', '../scripts/install.sh'],
  ['docs-assets/claude-code-demo.jpg', '../static/claude-code-demo.jpg'],
  ['docs-assets/quickstart-login.png', '../static/docs/quickstart-login.png'],
  ['docs-assets/quickstart-token-modal.png', '../static/docs/quickstart-token-modal.png'],
  ['docs-assets/quickstart-worker-created-modal.jpg', '../static/docs/quickstart-worker-created-modal.jpg'],
  ['docs-assets/quickstart-worker-startup-tool.jpg', '../static/docs/quickstart-worker-startup-tool.jpg'],
  ['docs-assets/quickstart-workers-page.png', '../static/docs/quickstart-workers-page.png'],
]

function syncSharedPublicAssetsPlugin(): Plugin {
  let rootDir = import.meta.dirname
  let publicDir = path.resolve(import.meta.dirname, 'public')
  let enabled = true

  const copyAsset = (sourceFile: string, targetFile: string) => {
    if (!fs.existsSync(sourceFile) || !fs.statSync(sourceFile).isFile()) {
      throw new Error(`Missing shared public asset source: ${sourceFile}`)
    }
    fs.mkdirSync(path.dirname(targetFile), { recursive: true })
    fs.copyFileSync(sourceFile, targetFile)
  }

  const cleanStaleDocsAssets = (docsAssetsDir: string, expectedFiles: Set<string>) => {
    if (!fs.existsSync(docsAssetsDir)) return
    const pruneDir = (dir: string) => {
      for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
        const entryPath = path.join(dir, entry.name)
        if (entry.isDirectory()) {
          pruneDir(entryPath)
          if (fs.readdirSync(entryPath).length === 0) {
            fs.rmdirSync(entryPath)
          }
        } else if (!expectedFiles.has(path.resolve(entryPath))) {
          fs.rmSync(entryPath, { force: true })
        }
      }
    }
    pruneDir(docsAssetsDir)
  }

  const syncAllAssets = () => {
    const docsAssetsDir = path.resolve(publicDir, 'docs-assets')
    const expectedDocsAssets = new Set<string>()
    for (const [publicPath, sourcePath] of SHARED_PUBLIC_ASSETS) {
      const sourceFile = path.resolve(rootDir, sourcePath)
      const targetFile = path.resolve(publicDir, ...publicPath.split('/'))
      copyAsset(sourceFile, targetFile)
      if (targetFile.startsWith(`${docsAssetsDir}${path.sep}`)) {
        expectedDocsAssets.add(targetFile)
      }
    }
    cleanStaleDocsAssets(docsAssetsDir, expectedDocsAssets)
  }

  return {
    name: 'sync-shared-public-assets',
    configResolved(config) {
      rootDir = config.root
      publicDir = config.publicDir || path.resolve(config.root, 'public')
      enabled = !config.build.ssr && config.mode !== 'test'
    },
    buildStart() {
      if (!enabled) return
      syncAllAssets()
    },
    configureServer(server) {
      if (!enabled) return
      const sourceToTarget = new Map<string, string>()
      for (const [publicPath, sourcePath] of SHARED_PUBLIC_ASSETS) {
        const sourceFile = path.resolve(rootDir, sourcePath)
        const targetFile = path.resolve(publicDir, ...publicPath.split('/'))
        sourceToTarget.set(sourceFile, targetFile)
      }
      server.watcher.add(Array.from(sourceToTarget.keys()))

      const handleSourceChange = (changedFile: string) => {
        const resolvedChanged = path.resolve(changedFile)
        const targetFile = sourceToTarget.get(resolvedChanged)
        if (!targetFile) return
        if (!fs.existsSync(resolvedChanged) || !fs.statSync(resolvedChanged).isFile()) return
        copyAsset(resolvedChanged, targetFile)
        server.ws.send({ type: 'full-reload' })
      }

      server.watcher.on('change', handleSourceChange)
      server.watcher.on('add', handleSourceChange)
    },
  }
}

// https://vite.dev/config/
export default defineConfig({
  plugins: [
    mdxPlugin,
    syncSharedPublicAssetsPlugin(),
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
