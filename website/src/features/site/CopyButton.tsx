import { useEffect, useRef, useState } from 'react'
import { Check, Copy } from 'lucide-react'

interface CopyButtonProps {
  getText: () => string
  ariaLabel: string
  className: string
  iconClassName?: string
}

export function CopyButton({ getText, ariaLabel, className, iconClassName = 'h-3.5 w-3.5' }: CopyButtonProps) {
  const [copied, setCopied] = useState(false)
  const mountedRef = useRef(true)
  const resetTimerRef = useRef<number | null>(null)

  useEffect(() => {
    mountedRef.current = true
    return () => {
      mountedRef.current = false
      if (resetTimerRef.current !== null) {
        window.clearTimeout(resetTimerRef.current)
        resetTimerRef.current = null
      }
    }
  }, [])

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(getText())
    } catch {
      return
    }
    if (!mountedRef.current) {
      return
    }
    setCopied(true)
    if (resetTimerRef.current !== null) {
      window.clearTimeout(resetTimerRef.current)
    }
    resetTimerRef.current = window.setTimeout(() => {
      resetTimerRef.current = null
      if (mountedRef.current) {
        setCopied(false)
      }
    }, 2000)
  }

  return (
    <button type="button" onClick={() => void handleCopy()} aria-label={ariaLabel} className={className}>
      {copied ? <Check className={iconClassName} /> : <Copy className={iconClassName} />}
    </button>
  )
}
