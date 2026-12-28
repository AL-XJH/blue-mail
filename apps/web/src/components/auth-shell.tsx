import type { ReactNode } from "react"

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
    <div className="flex min-h-dvh flex-col items-center justify-center bg-muted/25 px-3 py-6 sm:px-6 sm:py-10">
      <div className="w-full min-w-0 max-w-[440px]">
        <div className="mb-5 flex items-center justify-center gap-3 px-2 sm:mb-6">
          <img
            className="size-12 shrink-0 object-contain dark:hidden"
            src="/blue-mail-mark.svg"
            alt=""
          />
          <img className="hidden size-12 shrink-0 dark:block" src="/blue-mail-logo.svg" alt="" />
          <div className="min-w-0 wrap-anywhere text-balance text-xl font-semibold tracking-tight sm:text-2xl">
            {siteTitle}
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
