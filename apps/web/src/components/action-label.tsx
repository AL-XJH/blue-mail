import { LoaderCircle, type LucideIcon } from "lucide-react"

export function ActionLabel({
  icon: Icon,
  pendingText,
  children,
}: {
  icon: LucideIcon
  pendingText?: string
  children: string
}) {
  return (
    <>
      {pendingText !== undefined ? (
        <LoaderCircle aria-hidden="true" className="motion-safe:animate-spin" />
      ) : (
        <Icon aria-hidden="true" />
      )}
      <span className="truncate">{pendingText ?? children}</span>
    </>
  )
}
