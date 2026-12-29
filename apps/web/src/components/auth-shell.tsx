import type { ReactNode } from "react"
import { DEFAULT_SITE_TITLE } from "@/lib/constants"

// Keep the loading indicator in the existing auth chunk on the critical sign-in path.
export function AuthSpinner() {
  return (
    <span
      aria-hidden="true"
      className="size-4 shrink-0 rounded-full border-2 border-current border-t-transparent motion-safe:animate-spin"
    />
  )
}

// Shared frame for /login and /register: one compact brand lockup, one hairline
// card, no ambient animation. Keeps both auth surfaces on the same rhythm.
export function AuthShell({
  siteTitle,
  icon,
  heading,
  footer,
  children,
}: {
  siteTitle: string
  icon: ReactNode
  heading: string
  footer?: ReactNode
  children: ReactNode
}) {
  return (
    <div className="flex min-h-dvh flex-col items-center justify-start bg-muted/20 px-4 pt-6 pb-10 sm:justify-center sm:py-10">
      <div className="w-full max-w-[400px]">
        <div className="mb-6 flex flex-col items-center gap-3">
          {siteTitle === DEFAULT_SITE_TITLE && (
            <img
              src="/blue-mail-horizontal.png"
              alt={siteTitle}
              width={188}
              height={48}
              className="dark:hidden"
            />
          )}
          <div
            className={
              siteTitle === DEFAULT_SITE_TITLE
                ? "hidden dark:flex items-center gap-3"
                : "flex min-w-0 max-w-full items-center gap-3"
            }
          >
            <img src="/blue-mail-mark.svg" alt="" className="h-10 w-12 shrink-0 dark:hidden" />
            <img src="/blue-mail-logo.svg" alt="" className="hidden size-10 shrink-0 dark:block" />
            <span className="min-w-0 break-words text-xl font-semibold tracking-tight">
              {siteTitle}
            </span>
          </div>
        </div>
        <div className="auth-card rounded-lg border border-border bg-card px-4 py-5 min-[375px]:p-6 sm:p-7 [&_label]:block [&_label]:leading-5 [&_label]:transition-colors [&_div:focus-within>label]:text-brand-strong">
          <h1 className="mb-5 flex items-center gap-2.5 border-b border-border/80 pb-4 text-lg font-semibold tracking-tight text-foreground">
            <span
              aria-hidden="true"
              className="grid size-8 shrink-0 place-items-center rounded-lg bg-brand-soft text-brand-strong"
            >
              {icon}
            </span>
            {heading}
          </h1>
          {children}
        </div>
        {footer && (
          <div className="mt-5 flex flex-wrap items-center justify-center gap-1.5 text-sm text-muted-foreground">
            {footer}
          </div>
        )}
      </div>
    </div>
  )
}
