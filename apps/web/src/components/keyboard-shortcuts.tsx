import { ArrowLeft } from "lucide-react"
import { Button } from "@/components/ui/button"
import { DialogTitle } from "@/components/ui/dialog"
import { Switch } from "@/components/ui/switch"

function Shortcut({ label, keys }: { label: string; keys: string }) {
  return (
    <div className="flex items-center justify-between gap-3 py-1.5">
      <dt>{label}</dt>
      <dd>
        <kbd className="whitespace-nowrap rounded border bg-muted px-1.5 py-0.5 text-xs">
          {keys}
        </kbd>
      </dd>
    </div>
  )
}

export function KeyboardShortcuts({
  canCompose,
  canSearch,
  singleKeys,
  onSingleKeysChange,
  onBack,
}: {
  canCompose: boolean
  canSearch: boolean
  singleKeys: boolean
  onSingleKeysChange: (enabled: boolean) => void
  onBack: () => void
}) {
  return (
    <>
      <div className="flex items-center gap-2 pr-7">
        <Button
          type="button"
          size="icon"
          variant="ghost"
          aria-label="返回命令面板"
          onClick={onBack}
        >
          <ArrowLeft />
        </Button>
        <DialogTitle className="text-base">快捷键帮助</DialogTitle>
      </div>
      <div className="space-y-3 px-2 pb-2 text-sm">
        <dl>
          <Shortcut label="命令面板" keys="Ctrl / ⌘ + K" />
          <Shortcut label="选择命令" keys="↑ ↓" />
          <Shortcut label="执行命令" keys="Enter" />
          <Shortcut label="关闭面板" keys="Esc" />
        </dl>
        <div className="flex items-center justify-between border-t pt-3">
          <span className="font-medium">单键快捷键</span>
          <Switch
            aria-label="单键快捷键"
            checked={singleKeys}
            onCheckedChange={onSingleKeysChange}
          />
        </div>
        <dl className={singleKeys ? undefined : "text-muted-foreground"}>
          <Shortcut label="快捷键帮助" keys="?" />
          {canCompose && <Shortcut label="写邮件" keys="C" />}
          {canSearch && <Shortcut label="搜索邮件" keys="/" />}
        </dl>
        <p className="text-xs text-muted-foreground">
          {singleKeys
            ? "输入文字或打开其他弹窗时，单键快捷键暂停。"
            : "单键快捷键已关闭，可从命令面板重新开启。"}
        </p>
        {canSearch && (
          <dl className="border-t pt-2">
            <Shortcut label="在邮件列表中移动焦点" keys="↑ ↓ / Home End" />
            <Shortcut label="打开焦点所在的邮件" keys="Enter" />
          </dl>
        )}
        {canCompose && (
          <dl className="border-t pt-2">
            <Shortcut label="写信时准备发送" keys="Ctrl / ⌘ + Enter" />
          </dl>
        )}
      </div>
    </>
  )
}
