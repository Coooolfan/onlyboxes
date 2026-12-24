import { useState } from 'react'
import { Check, Copy } from 'lucide-react'

interface CopyButtonProps {
  getText: () => string
  ariaLabel: string
  className: string
  iconClassName?: string
}

export function CopyButton({ getText, ariaLabel, className, iconClassName = 'h-3.5 w-3.5' }: CopyButtonProps) {
  const [copied, setCopied] = useState(false)

  const handleCopy = () => {
    void navigator.clipboard.writeText(getText())
    setCopied(true)
    window.setTimeout(() => setCopied(false), 2000)
  }

  return (
    <button type="button" onClick={handleCopy} aria-label={ariaLabel} className={className}>
      {copied ? <Check className={iconClassName} /> : <Copy className={iconClassName} />}
    </button>
  )
}
