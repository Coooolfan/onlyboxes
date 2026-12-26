import { createElement, type ComponentPropsWithoutRef, useRef } from 'react'
import { Link } from 'react-router-dom'
import { CopyButton } from '../site/CopyButton'

function mergeClassName(...values: Array<string | undefined>) {
  return values.filter(Boolean).join(' ')
}

function styled<K extends keyof HTMLElementTagNameMap>(tag: K, base: string) {
  return ({ className, ...props }: ComponentPropsWithoutRef<K>) =>
    createElement(tag, { ...props, className: mergeClassName(base, className) })
}

export const mdxComponents = {
  h1: styled('h1', 'mb-4 scroll-mt-28 text-4xl font-semibold tracking-tight text-(--ob-ink) sm:text-5xl'),
  h2: styled('h2', 'mt-10 scroll-mt-28 text-2xl font-semibold tracking-tight text-(--ob-ink)'),
  h3: styled('h3', 'mt-8 scroll-mt-28 text-xl font-semibold tracking-tight text-(--ob-ink)'),
  h4: styled('h4', 'mt-6 scroll-mt-28 text-lg font-semibold tracking-tight text-(--ob-ink)'),
  p: styled('p', 'mt-5 text-base leading-8 text-(--ob-muted)'),
  ul: styled('ul', 'mt-5 list-disc space-y-3 pl-6 text-base leading-8 text-(--ob-muted)'),
  ol: styled('ol', 'mt-5 list-decimal space-y-3 pl-6 text-base leading-8 text-(--ob-muted)'),
  li: styled('li', 'pl-1'),
  blockquote: styled(
    'blockquote',
    'mt-6 rounded border border-(--ob-line) bg-(--ob-surface) px-5 py-4 text-sm leading-7 text-(--ob-muted)',
  ),
  hr: styled('hr', 'my-10 border-(--ob-line)'),
  a: ({
    className,
    href = '',
    ...props
  }: ComponentPropsWithoutRef<'a'>) => {
    const mergedClassName = mergeClassName(
      'font-medium text-(--ob-ink) underline decoration-(--ob-line) underline-offset-4 transition hover:decoration-(--ob-ink)',
      className,
    )

    if (href.startsWith('/')) {
      return <Link className={mergedClassName} to={href} {...props} />
    }

    if (/^https?:\/\//.test(href)) {
      return <a className={mergedClassName} href={href} target="_blank" rel="noreferrer" {...props} />
    }

    return <a className={mergedClassName} href={href} {...props} />
  },
  code: styled('code', 'rounded-sm bg-(--ob-code-bg) px-1.5 py-0.5 font-mono text-[0.92em] text-(--ob-code-text)'),
  pre: ({ className, children, ...props }: ComponentPropsWithoutRef<'pre'>) => {
    const ref = useRef<HTMLPreElement>(null)

    return (
      <div className="group relative mt-6">
        <pre
          ref={ref}
          className={mergeClassName(
            'overflow-x-auto rounded border border-(--ob-line) bg-(--ob-pre-bg) px-5 py-4 text-sm leading-7 text-(--ob-pre-text) [&_code]:bg-transparent [&_code]:p-0 [&_code]:text-inherit [&_code]:text-[length:inherit]',
            className,
          )}
          {...props}
        >
          {children}
        </pre>
        <CopyButton
          getText={() => ref.current?.textContent ?? ''}
          ariaLabel="Copy code"
          className="absolute top-2.5 right-2.5 rounded bg-(--ob-pre-bg) p-1.5 text-(--ob-pre-text) opacity-0 transition-opacity group-hover:opacity-70"
        />
      </div>
    )
  },
  table: ({ className, ...props }: ComponentPropsWithoutRef<'table'>) => (
    <div className="mt-6 overflow-x-auto rounded border border-(--ob-line)">
      <table className={mergeClassName('min-w-full border-collapse text-left text-sm text-(--ob-muted)', className)} {...props} />
    </div>
  ),
  thead: styled('thead', 'bg-(--ob-surface) text-(--ob-ink)'),
  th: styled('th', 'border-b border-(--ob-line) px-4 py-3 font-semibold'),
  td: styled('td', 'border-b border-(--ob-line) px-4 py-3 align-top'),
  img: ({ className, alt = '', ...props }: ComponentPropsWithoutRef<'img'>) => (
    <img
      className={mergeClassName('mt-6', className)}
      alt={alt}
      loading="lazy"
      {...props}
    />
  ),
}
