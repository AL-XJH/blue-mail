import * as React from "react"
import { Check, CircleAlert, Contrast, Monitor, Moon, Palette, RotateCcw } from "lucide-react"
import { Button } from "@/components/ui/button"
import {
  Dialog,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/ui/dialog"
import { Switch } from "@/components/ui/switch"
import { uiText, useLanguage } from "@/lib/language"
import {
  activePalette,
  applyAppearance,
  applyTheme,
  defaultAppearance,
  getInitialTheme,
  getThemePreferences,
  patchAppearance,
  retryThemePreferences,
  syncThemePreferences,
  watchAppearance,
  palettes,
  shapes,
} from "@/lib/theme"
import { cn } from "@/lib/utils"

const paletteLabels = {
  blue: "海蓝",
  jade: "抹茶",
  violet: "藤紫",
  clay: "柿染",
  amber: "琥珀",
  rose: "樱粉",
  lagoon: "藏青",
  graphite: "石墨",
  pine: "松绿",
  cyan: "浅葱",
  plum: "梅紫",
  vermilion: "朱红",
}
const shapeLabels = { classic: "经典", soft: "柔和", raised: "立体", flat: "平直" }

const option =
  "h-auto min-h-11 min-w-0 flex-col gap-0.5 px-1.5 py-0.5 text-[0.8125rem] leading-4 sm:min-h-14 sm:gap-1 sm:py-1"
const preview =
  "flex h-5 w-full max-w-14 shrink-0 overflow-hidden border sm:h-7 forced-colors:forced-color-adjust-none"
const selectedOption =
  "border-brand bg-brand-soft font-semibold text-brand-strong shadow-none hover:border-brand hover:bg-brand-soft hover:text-brand-strong hover:shadow-none forced-colors:underline forced-colors:underline-offset-2"
const preferenceTile =
  "flex min-w-0 cursor-pointer items-center gap-2 rounded-lg border bg-muted/50 px-2.5 py-2.5 transition-colors hover:bg-accent/65 has-[[data-state=checked]]:border-brand/50 has-[[data-state=checked]]:bg-brand-soft sm:px-3"

// 键盘在当前网格内移动。复用点击路径，让跨标签页合并、保存失败提示保持一致。
function moveOption(event: React.KeyboardEvent<HTMLDivElement>, columns: number) {
  if (
    event.defaultPrevented ||
    event.nativeEvent.isComposing ||
    event.altKey ||
    event.ctrlKey ||
    event.metaKey ||
    event.shiftKey
  )
    return
  const options = Array.from(event.currentTarget.querySelectorAll<HTMLButtonElement>("button"))
  const current = options.findIndex((button) => button === event.target)
  if (current < 0) return
  const steps: Record<string, number> = {
    ArrowRight: 1,
    ArrowLeft: -1,
    ArrowUp: -columns,
    ArrowDown: columns,
    Home: -current,
    End: options.length - 1 - current,
  }
  if (!Object.hasOwn(steps, event.key)) return
  event.preventDefault()
  event.stopPropagation()
  const next = (current + steps[event.key] + options.length) % options.length
  if (next === current) return
  options[next].focus()
  options[next].click()
}

export function AppearancePicker({ compact = false }: { compact?: boolean }) {
  useLanguage()
  const [{ appearance, dark, saved }, setPreferences] = React.useReducer(
    reconcilePreferences,
    undefined,
    getThemePreferences
  )
  React.useLayoutEffect(() => watchAppearance(setPreferences), [])
  const [open, setOpen] = React.useState(false)
  const [retryFailed, setRetryFailed] = React.useState(false)
  const doneRef = React.useRef<HTMLButtonElement>(null)
  const switchId = React.useId()
  const contrastId = React.useId()
  const motionId = React.useId()
  const motionLabelId = React.useId()
  const motionHintId = React.useId()
  const splitId = React.useId()
  const splitLabelId = React.useId()
  const splitHintId = React.useId()
  const selectedPalette = activePalette(appearance, dark)
  const label = uiText("主题外观")

  function update() {
    setPreferences(syncThemePreferences())
  }

  function change(patch: Parameters<typeof patchAppearance>[0]) {
    setRetryFailed(false)
    patchAppearance(patch)
    update()
  }
  function changeMode(next: boolean) {
    setRetryFailed(false)
    applyTheme(next, true)
    update()
  }

  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild>
        <Button
          type="button"
          variant={compact ? "ghost" : "outline"}
          size={compact ? "icon" : "default"}
          aria-label={compact ? label : undefined}
          title={compact ? label : undefined}
          className={compact ? "size-8 shrink-0" : "shrink-0 px-2.5 sm:px-4"}
        >
          <Palette aria-hidden="true" className="text-brand-strong" />
          {!compact && label}
        </Button>
      </DialogTrigger>
      <DialogContent
        className="w-[calc(100%-2rem)] max-w-sm grid-rows-[auto_minmax(0,1fr)_auto] gap-3.5 overflow-hidden bg-card p-4 sm:gap-5 sm:p-5"
        aria-describedby={undefined}
      >
        <DialogHeader>
          <DialogTitle className="flex items-center gap-2.5">
            <span className="grid size-8 place-items-center rounded-lg bg-brand-soft text-brand-strong">
              <Palette aria-hidden="true" className="size-[1.125rem]" />
            </span>
            {label}
          </DialogTitle>
        </DialogHeader>
        <div className="-mx-1 min-h-0 space-y-2.5 overflow-y-auto px-1 py-1 sm:space-y-5">
          <div className="grid grid-cols-2 gap-2 text-[0.8125rem] font-medium">
            <label htmlFor={switchId} className={preferenceTile}>
              <Moon
                aria-hidden="true"
                className="hidden size-4 shrink-0 text-brand-strong min-[390px]:block"
              />
              <span className="flex-1">{uiText("深色模式")}</span>
              <Switch id={switchId} checked={dark} onCheckedChange={changeMode} />
            </label>
            <label htmlFor={contrastId} className={preferenceTile}>
              <Contrast
                aria-hidden="true"
                className="hidden size-4 shrink-0 text-brand-strong min-[390px]:block"
              />
              <span className="flex-1">{uiText("高对比度")}</span>
              <Switch
                id={contrastId}
                checked={appearance.contrast === "more"}
                onCheckedChange={(checked) => change({ contrast: checked ? "more" : undefined })}
              />
            </label>
          </div>
          <fieldset className="group/options min-w-0">
            <legend className="mb-1.5 text-sm font-semibold sm:mb-2">
              {uiText(appearance.darkPalette ? (dark ? "深色模式配色" : "浅色模式配色") : "配色")}
              <span
                aria-hidden="true"
                className="ml-2 invisible text-xs font-normal text-muted-foreground group-has-[:focus-visible]/options:visible"
              >
                {uiText("方向键切换")}
              </span>
            </legend>
            <div className="grid grid-cols-4 gap-2" onKeyDown={(event) => moveOption(event, 4)}>
              {palettes.map((palette) => {
                const selected = selectedPalette === palette
                return (
                  <Button
                    key={palette}
                    type="button"
                    variant="outline"
                    aria-pressed={selected}
                    aria-keyshortcuts="ArrowLeft ArrowRight ArrowUp ArrowDown Home End"
                    tabIndex={selected ? 0 : -1}
                    className={cn(option, selected && selectedOption)}
                    onClick={() =>
                      change((current) =>
                        // 模式可能已在另一标签页切换，storage 通知还在排队。
                        current.darkPalette && getInitialTheme()
                          ? { darkPalette: palette }
                          : { palette }
                      )
                    }
                  >
                    <span
                      aria-hidden="true"
                      data-swatch={palette}
                      className={cn(preview, "rounded-md border-foreground/15 bg-clip-padding")}
                    >
                      <span className="grid min-w-0 flex-1 place-items-center">
                        {selected && <Check strokeWidth={2.5} />}
                      </span>
                      <span className="w-1/5 bg-[hsl(var(--swatch-soft))]" />
                      <span className="w-1/5 bg-[hsl(var(--swatch-surface))]" />
                    </span>
                    {uiText(paletteLabels[palette])}
                  </Button>
                )
              })}
            </div>
          </fieldset>
          <fieldset className="group/options min-w-0">
            <legend className="mb-1.5 text-sm font-semibold sm:mb-2">
              {uiText("界面样式")}
              <span
                aria-hidden="true"
                className="ml-2 invisible text-xs font-normal text-muted-foreground group-has-[:focus-visible]/options:visible"
              >
                {uiText("方向键切换")}
              </span>
            </legend>
            <div className="grid grid-cols-4 gap-2" onKeyDown={(event) => moveOption(event, 1)}>
              {shapes.map((shape) => {
                const selected = appearance.shape === shape
                return (
                  <Button
                    key={shape}
                    type="button"
                    variant="outline"
                    aria-pressed={selected}
                    aria-keyshortcuts="ArrowLeft ArrowRight ArrowUp ArrowDown Home End"
                    tabIndex={selected ? 0 : -1}
                    className={cn(option, selected && selectedOption)}
                    onClick={() => change({ shape })}
                  >
                    <span
                      aria-hidden="true"
                      data-shape={shape}
                      className={cn(
                        preview,
                        "items-center rounded-lg border-brand/60 bg-card data-[shape=raised]:shadow-[var(--control-shadow)]"
                      )}
                    >
                      <span className="grid h-full w-2/5 min-w-4 place-items-center bg-brand text-brand-foreground">
                        {selected && <Check strokeWidth={2.5} />}
                      </span>
                      <span className="grid min-w-0 flex-1 gap-1 px-1.5">
                        <span className="h-1 rounded-sm bg-brand/55" />
                        <span className="h-0.5 w-2/3 rounded-sm bg-brand/30" />
                      </span>
                    </span>
                    {uiText(shapeLabels[shape])}
                  </Button>
                )
              })}
            </div>
          </fieldset>
          <label htmlFor={motionId} className={preferenceTile}>
            <span className="grid flex-1 gap-0.5">
              <span id={motionLabelId} className="text-[0.8125rem] font-medium">
                {uiText("减少动态效果")}
              </span>
              <span id={motionHintId} className="text-xs text-muted-foreground">
                {uiText("关闭时跟随系统")}
              </span>
            </span>
            <Switch
              id={motionId}
              aria-labelledby={motionLabelId}
              aria-describedby={motionHintId}
              checked={appearance.motion === "reduce"}
              onCheckedChange={(checked) => change({ motion: checked ? "reduce" : undefined })}
            />
          </label>
          <label htmlFor={splitId} className={preferenceTile}>
            <span className="grid flex-1 gap-0.5">
              <span id={splitLabelId} className="text-[0.8125rem] font-medium">
                {uiText("分开设置明暗配色")}
              </span>
              <span id={splitHintId} className="text-xs text-muted-foreground">
                {appearance.darkPalette
                  ? uiText("浅色用{0}，深色用{1}。关闭后共用当前配色。", [
                      paletteLabels[appearance.palette],
                      paletteLabels[appearance.darkPalette],
                    ])
                  : uiText("开启后，切换深色模式可单独选色")}
              </span>
            </span>
            <Switch
              id={splitId}
              aria-labelledby={splitLabelId}
              aria-describedby={splitHintId}
              checked={!!appearance.darkPalette}
              onCheckedChange={(checked) =>
                change((current) =>
                  checked
                    ? { darkPalette: current.darkPalette ?? current.palette }
                    : { palette: activePalette(current, getInitialTheme()), darkPalette: undefined }
                )
              }
            />
          </label>
          <div className="flex items-center gap-2">
            <p
              role="status"
              className={cn(
                "flex flex-1 items-center gap-2 text-xs leading-5",
                saved ? "text-muted-foreground" : "text-warning-strong"
              )}
            >
              {saved ? (
                <Monitor aria-hidden="true" className="size-4 shrink-0" />
              ) : (
                <CircleAlert aria-hidden="true" className="size-4 shrink-0" />
              )}
              {uiText(
                saved
                  ? "仅在此浏览器生效"
                  : retryFailed
                    ? "仍无法保存，请检查浏览器存储设置"
                    : "无法保存偏好，刷新后可能丢失更改"
              )}
            </p>
            {!saved && (
              <Button
                type="button"
                variant="outline"
                size="sm"
                onClick={() => {
                  const success = retryThemePreferences()
                  setRetryFailed(!success)
                  if (success) doneRef.current?.focus()
                  update()
                }}
              >
                {uiText("重试保存")}
              </Button>
            )}
          </div>
        </div>
        <DialogFooter className="flex-row justify-between border-t pt-3 sm:justify-between sm:pt-4">
          <Button
            type="button"
            variant="ghost"
            className="px-2 text-muted-foreground"
            onClick={() => {
              applyAppearance(defaultAppearance)
              changeMode(false)
            }}
          >
            <RotateCcw />
            {uiText("恢复默认")}
          </Button>
          <Button ref={doneRef} type="button" className="min-w-20" onClick={() => setOpen(false)}>
            {uiText("完成")}
          </Button>
        </DialogFooter>
      </DialogContent>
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
    current.appearance.darkPalette === next.appearance.darkPalette &&
    current.appearance.motion === next.appearance.motion &&
    current.appearance.shape === next.appearance.shape
    ? current
    : next
}
