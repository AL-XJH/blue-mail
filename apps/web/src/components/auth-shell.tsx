import type { ReactNode } from "react"
import { Mail } from "lucide-react"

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
    <div className="flex min-h-screen flex-col items-center justify-center bg-muted/20 px-4 py-10">
      <div className="w-full max-w-[400px]">
        <div className="mb-6 flex flex-col items-center gap-3">
          <span
            aria-hidden="true"
            className="flex h-10 w-10 items-center justify-center rounded-lg border border-border/80 bg-card text-brand shadow-[var(--control-shadow)]"
          >
            <Mail className="h-5 w-5" strokeWidth={1.6} />
          </span>
          <div className="text-xl font-semibold tracking-tight">{siteTitle}</div>
        </div>
        <div className="auth-card rounded-lg border border-border/80 bg-card p-6">
          <h1 className="mb-5 flex items-center gap-2 text-sm font-medium text-foreground">
            {icon}
            {heading}
          </h1>
          {children}
        </div>
        {footer && (
          <div className="mt-6 flex items-center justify-center gap-1.5 text-sm text-muted-foreground">
            {footer}
          </div>
        )}
      </div>
    </div>
  )
}
