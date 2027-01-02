import * as React from "react"
import { Palette } from "lucide-react"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { uiText, useLanguage } from "@/lib/language"
import { createDialogModule } from "@/lib/dialog-module"
import { getThemePreferences, syncThemePreferences, watchAppearance } from "@/lib/theme"

const AppearancePickerContent = createDialogModule(
  () => import("./appearance-picker-content"),
  "主题外观"
)

export function AppearancePicker({
  trigger,
  fallbackTrigger,
}: {
  trigger?: React.ReactElement
  fallbackTrigger?: React.ReactElement
}) {
  useLanguage()
  const [preferences, setPreferences] = React.useReducer(
    reconcilePreferences,
    undefined,
    getThemePreferences
  )
  React.useLayoutEffect(() => watchAppearance(setPreferences), [])
  const [open, setOpen] = React.useState(false)
  const [requested, setRequested] = React.useState(false)
  function onOpenChange(value: boolean) {
    if (value) setRequested(true)
    setOpen(value)
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <React.Suspense fallback={<DialogTrigger asChild>{fallbackTrigger}</DialogTrigger>}>
        <DialogTrigger asChild>
          {trigger ?? (
            <Button
              type="button"
              variant="outline"
              className="group/appearance min-w-0 max-w-full shrink-0 px-2.5 sm:px-4"
            >
              <Palette
                aria-hidden="true"
                className="text-icon-muted transition-colors group-hover/appearance:text-icon-hover group-focus-visible/appearance:text-icon-hover group-data-[state=open]/appearance:text-icon-selected"
              />
              <span className="truncate">{uiText("主题外观")}</span>
            </Button>
          )}
        </DialogTrigger>
      </React.Suspense>
      <React.Suspense
        fallback={
          <DialogContent aria-describedby={undefined} aria-busy="true">
            <DialogHeader>
              <DialogTitle>{uiText("主题外观")}</DialogTitle>
            </DialogHeader>
            <p role="status" className="text-sm text-muted-foreground">
              {uiText("加载中...")}
            </p>
          </DialogContent>
        }
      >
        {requested && (
          <AppearancePickerContent
            preferences={preferences}
            update={() => setPreferences(syncThemePreferences())}
            onClose={() => setOpen(false)}
          />
        )}
      </React.Suspense>
    </Dialog>
  )
}

type Preferences = ReturnType<typeof getThemePreferences>

// 首帧、恢复浏览器历史和延迟到达的跨标签页通知可能重复报告同一偏好。
function reconcilePreferences(current: Preferences, next: Preferences) {
  return current.dark === next.dark &&
    current.saved === next.saved &&
    current.appearance.contrast === next.appearance.contrast &&
    current.appearance.palette === next.appearance.palette &&
    current.appearance.motion === next.appearance.motion &&
    current.appearance.shape === next.appearance.shape
    ? current
    : next
}
