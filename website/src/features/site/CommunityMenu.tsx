import { useEffect, useId, useRef, useState } from 'react'
import { Check, ChevronDown, Copy, ExternalLink, Users } from 'lucide-react'
import type { DocsLocale } from '../docs/registry'

const QQ_GROUP_NUMBER = '1141980470'
const QQ_GROUP_URL = 'https://qm.qq.com/q/CdFn5zRvgY'
const DISCORD_INVITE_URL = 'https://discord.gg/9SHVn5WkAw'

const communityCopy = {
  en: {
    community: 'Community',
    discord: 'Discord',
    discordDescription: 'Join the Discord server',
    qqGroup: 'QQ Group',
    openQQGroup: 'Join the QQ group',
    copyQQGroup: 'Copy QQ group number',
    copied: 'Copied',
    scanQQ: 'Scan with QQ to join',
    qqQrAlt: 'QQ group QR code',
  },
  'zh-CN': {
    community: '社区',
    discord: 'Discord',
    discordDescription: '加入 Discord 服务器',
    qqGroup: 'QQ 群',
    openQQGroup: '加入 QQ 群',
    copyQQGroup: '复制 QQ 群号',
    copied: '已复制',
    scanQQ: '使用 QQ 扫码加入',
    qqQrAlt: 'QQ 群二维码',
  },
} as const

interface CommunityMenuProps {
  isDark: boolean
  locale: DocsLocale
}

export function CommunityMenu({ isDark, locale }: CommunityMenuProps) {
  const [isOpen, setIsOpen] = useState(false)
  const [copied, setCopied] = useState(false)
  const rootRef = useRef<HTMLDivElement>(null)
  const buttonRef = useRef<HTMLButtonElement>(null)
  const copyResetTimeoutRef = useRef<number | null>(null)
  const menuId = useId()
  const copy = communityCopy[locale]

  useEffect(() => {
    if (!isOpen) return

    const handlePointerDown = (event: PointerEvent) => {
      if (!(event.target instanceof Node) || !rootRef.current?.contains(event.target)) {
        setIsOpen(false)
      }
    }

    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return
      setIsOpen(false)
      buttonRef.current?.focus()
    }

    document.addEventListener('pointerdown', handlePointerDown)
    document.addEventListener('keydown', handleKeyDown)

    return () => {
      document.removeEventListener('pointerdown', handlePointerDown)
      document.removeEventListener('keydown', handleKeyDown)
    }
  }, [isOpen])

  useEffect(() => {
    if (!isOpen) {
      setCopied(false)
    }
  }, [isOpen])

  useEffect(() => {
    return () => {
      if (copyResetTimeoutRef.current !== null) {
        window.clearTimeout(copyResetTimeoutRef.current)
      }
    }
  }, [])

  const handleCopyQQGroup = async () => {
    try {
      await navigator.clipboard.writeText(QQ_GROUP_NUMBER)
      setCopied(true)

      if (copyResetTimeoutRef.current !== null) {
        window.clearTimeout(copyResetTimeoutRef.current)
      }

      copyResetTimeoutRef.current = window.setTimeout(() => {
        setCopied(false)
        copyResetTimeoutRef.current = null
      }, 2000)
    } catch {
      setCopied(false)
    }
  }

  const itemClass = `flex w-full items-center justify-between gap-3 rounded-lg px-3 py-2.5 text-left text-sm transition-colors duration-300 ${
    isDark ? 'text-neutral-200 hover:bg-neutral-900' : 'text-neutral-700 hover:bg-neutral-100'
  }`

  return (
    <div ref={rootRef} className="relative">
      <button
        ref={buttonRef}
        type="button"
        aria-label={copy.community}
        aria-expanded={isOpen}
        aria-controls={isOpen ? menuId : undefined}
        onClick={() => setIsOpen((value) => !value)}
        className={`inline-flex items-center gap-2 rounded-md px-3 py-2 text-sm font-medium transition-colors duration-300 ${
          isDark
            ? 'text-neutral-400 hover:bg-neutral-900 hover:text-white'
            : 'text-neutral-500 hover:bg-neutral-100 hover:text-black'
        }`}
      >
        <Users className="h-4 w-4" />
        <span className="hidden md:inline">{copy.community}</span>
        <ChevronDown className={`hidden h-3.5 w-3.5 transition-transform duration-200 sm:inline ${isOpen ? 'rotate-180' : ''}`} />
      </button>

      {isOpen ? (
        <div
          id={menuId}
          aria-label={copy.community}
          className={`absolute right-0 top-full z-50 mt-2 w-64 rounded-xl border p-2 shadow-xl transition-colors duration-300 ${
            isDark
              ? 'border-neutral-800 bg-neutral-950 text-white'
              : 'border-neutral-200 bg-white text-black'
          }`}
        >
          <a
            href={DISCORD_INVITE_URL}
            target="_blank"
            rel="noopener noreferrer"
            onClick={() => setIsOpen(false)}
            className={itemClass}
          >
            <span className="min-w-0">
              <span className="block font-medium">{copy.discord}</span>
              <span className="mt-0.5 block text-xs text-neutral-500">
                {copy.discordDescription}
              </span>
            </span>
            <ExternalLink className="h-4 w-4 shrink-0 text-neutral-400" />
          </a>

          <div className={`relative ${itemClass}`}>
            <a
              href={QQ_GROUP_URL}
              target="_blank"
              rel="noopener noreferrer"
              aria-label={copy.openQQGroup}
              onClick={() => setIsOpen(false)}
              className="min-w-0 flex-1 after:absolute after:inset-0 after:z-10 after:content-['']"
            >
              <span className="block font-medium">{copy.qqGroup}</span>
              <span className="mt-0.5 block font-mono text-xs text-neutral-500">
                {QQ_GROUP_NUMBER}
              </span>
            </a>
            <button
              type="button"
              aria-label={copy.copyQQGroup}
              onClick={handleCopyQQGroup}
              className={`relative z-20 shrink-0 rounded p-1 transition-colors duration-300 ${
                isDark
                  ? 'text-neutral-400 hover:bg-neutral-800 hover:text-white'
                  : 'text-neutral-400 hover:bg-neutral-200 hover:text-black'
              }`}
            >
              {copied ? (
                <Check className="h-4 w-4 text-green-500" />
              ) : (
                <Copy className="h-4 w-4" />
              )}
              <span className="sr-only" aria-live="polite">{copied ? copy.copied : ''}</span>
            </button>
            <ExternalLink className="h-4 w-4 shrink-0 text-neutral-400" />
          </div>

          <div className={`mx-1 mt-2 border-t px-2 pb-1 pt-3 ${isDark ? 'border-neutral-800' : 'border-neutral-200'}`}>
            <img
              src="/community/qq-group-qr.jpg"
              alt={copy.qqQrAlt}
              width="320"
              height="320"
              loading="lazy"
              decoding="async"
              className="mx-auto h-40 w-40 rounded-lg bg-white"
            />
            <p className="mt-2 text-center text-xs text-neutral-500">{copy.scanQQ}</p>
          </div>
        </div>
      ) : null}
    </div>
  )
}
